<!-- Copyright (c) 2025-now SuInk.
     Licensed under the Limited Redistribution License in the repository root. -->

<template>
  <div class="wordcloud-chart">
    <p v-if="placed.length > 0" class="wordcloud-legend muted">
      {{ cloud.messages }} 条发言 · {{ cloud.speakers }} 人 · 字越大说得越多
      <template v-if="cloud.truncated">（只统计了最近这批消息）</template>
      <template v-if="cloud.segmenter === 'ngram'"> · 未开启词典分词，按字组粗切</template>
    </p>
    <svg
      v-if="placed.length > 0"
      :viewBox="`0 0 ${width} ${height}`"
      class="wordcloud-svg"
      role="img"
      :aria-label="`群聊词云：${placed.length} 个高频词`"
    >
      <text
        v-for="word in placed"
        :key="word.text"
        :font-size="word.size"
        :fill="word.color"
        :transform="word.transform"
        class="wordcloud-word"
      >
        {{ word.text }}
        <title>{{ word.text }}：{{ word.count }} 条消息提到</title>
      </text>
    </svg>
    <p v-else class="wordcloud-empty muted">这段时间群里没有足够的发言，先聊几句再看。</p>
  </div>
</template>

<script setup lang="ts">
import { computed } from "vue";
import type { GroupWordCloud, GroupWordCloudWord } from "../api";

const props = defineProps<{ cloud: GroupWordCloud }>();

// 和后端出图（model/assistant/group_wordcloud_raster.go）同一套：白底、viridis
// 随机取色、约一成竖排；按字形真实像素找空位，小词能塞进大字的缝里。
const width = 800;
const height = 600;
const minFont = 7;
const margin = 2;
const preferHorizontal = 0.9;
const relativeScaling = 0.5;
const fontFamily = `"PingFang SC", "Noto Sans CJK SC", "Microsoft YaHei", "Source Han Sans SC", sans-serif`;

const viridis = ["#440154", "#482475", "#414487", "#355f8d", "#2a788e", "#21918c", "#22a884", "#44bf70", "#7ad151", "#bddf26", "#fde725"];

function viridisColor(t: number): string {
  const scaled = Math.min(1, Math.max(0, t)) * (viridis.length - 1);
  const index = Math.min(Math.floor(scaled), viridis.length - 2);
  const frac = scaled - index;
  const from = viridis[index].match(/\w\w/g)!.map((hex) => parseInt(hex, 16));
  const to = viridis[index + 1].match(/\w\w/g)!.map((hex) => parseInt(hex, 16));
  return `rgb(${from.map((value, channel) => Math.round(value + (to[channel] - value) * frac)).join(",")})`;
}

// 同一批词每次排出来一样，切换区间再切回来不会整张图乱跳。
function seededRandom(words: GroupWordCloudWord[]): () => number {
  let seed = 2166136261;
  for (const word of words) {
    for (const char of `${word.text}:${word.count};`) seed = Math.imul(seed ^ char.charCodeAt(0), 16777619);
  }
  return () => {
    seed = (seed + 0x6d2b79f5) | 0;
    let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

interface Glyph {
  w: number;
  h: number;
  // 文字基线原点在框内的位置（竖排时是转过之后的）。
  originX: number;
  originY: number;
  // 有墨的像素，null 表示量不到字形（测试环境），整块框都算占用。
  ink: Uint8Array | null;
}

let glyphContext: CanvasRenderingContext2D | null | undefined;

function glyphFor(text: string, size: number, vertical: boolean): Glyph | null {
  if (glyphContext === undefined) {
    glyphContext =
      typeof document === "undefined" ? null : document.createElement("canvas").getContext("2d", { willReadFrequently: true });
  }
  const ctx = glyphContext;
  let left = 0;
  let right = [...text].reduce((sum, char) => sum + (char.charCodeAt(0) > 0xff ? size : size * 0.6), 0);
  let ascent = size * 0.88;
  let descent = size * 0.12;
  if (ctx) {
    ctx.font = `${size}px ${fontFamily}`;
    const metrics = ctx.measureText(text);
    left = metrics.actualBoundingBoxLeft;
    right = metrics.actualBoundingBoxRight;
    ascent = metrics.actualBoundingBoxAscent;
    descent = metrics.actualBoundingBoxDescent;
  }
  const textW = Math.ceil(left + right);
  const textH = Math.ceil(ascent + descent);
  if (textW <= 0 || textH <= 0) return null;
  // 竖排整体逆时针转 90°，从下往上读：原点落在 (ascent, right)。
  const [w, h] = vertical ? [textH, textW] : [textW, textH];
  const [originX, originY] = vertical ? [ascent, right] : [left, ascent];
  if (!ctx) return { w, h, originX, originY, ink: null };
  const canvas = ctx.canvas;
  if (canvas.width < w || canvas.height < h) {
    canvas.width = Math.max(canvas.width, w);
    canvas.height = Math.max(canvas.height, h);
  }
  ctx.setTransform(1, 0, 0, 1, 0, 0);
  ctx.clearRect(0, 0, w, h);
  ctx.font = `${size}px ${fontFamily}`;
  ctx.textBaseline = "alphabetic";
  ctx.fillStyle = "#000";
  ctx.translate(originX, originY);
  if (vertical) ctx.rotate(-Math.PI / 2);
  ctx.fillText(text, 0, 0);
  const pixels = ctx.getImageData(0, 0, w, h).data;
  const ink = new Uint8Array(w * h);
  for (let i = 0; i < ink.length; i += 1) ink[i] = pixels[i * 4 + 3] > 0x20 ? 1 : 0;
  return { w, h, originX, originY, ink };
}

// 记录哪些像素已经有字，积分图一次扫出所有能放下某个框的左上角。
class Occupancy {
  used = new Uint8Array(width * height);
  integral = new Int32Array((width + 1) * (height + 1));

  sample(w: number, h: number, random: () => number): [number, number] | null {
    if (w > width || h > height) return null;
    const stride = width + 1;
    const integral = this.integral;
    const free = (x: number, y: number) =>
      integral[(y + h) * stride + x + w] - integral[y * stride + x + w] - integral[(y + h) * stride + x] + integral[y * stride + x] === 0;
    let hits = 0;
    for (let y = 0; y <= height - h; y += 1) for (let x = 0; x <= width - w; x += 1) if (free(x, y)) hits += 1;
    if (hits === 0) return null;
    let pick = Math.floor(random() * hits);
    for (let y = 0; y <= height - h; y += 1) {
      for (let x = 0; x <= width - w; x += 1) {
        if (!free(x, y)) continue;
        if (pick === 0) return [x, y];
        pick -= 1;
      }
    }
    return null;
  }

  mark(glyph: Glyph, left: number, top: number) {
    for (let y = 0; y < glyph.h; y += 1) {
      for (let x = 0; x < glyph.w; x += 1) {
        if (glyph.ink && !glyph.ink[y * glyph.w + x]) continue;
        const px = left + x;
        const py = top + y;
        if (px < width && py < height) this.used[py * width + px] = 1;
      }
    }
    const stride = width + 1;
    for (let y = top; y < height; y += 1) {
      let row = 0;
      for (let x = 0; x < width; x += 1) {
        row += this.used[y * width + x];
        this.integral[(y + 1) * stride + x + 1] = this.integral[y * stride + x + 1] + row;
      }
    }
  }
}

interface PlacedWord {
  text: string;
  count: number;
  size: number;
  color: string;
  transform: string;
}

// 按词频从大到小放：字号随词频按 relativeScaling 缩，放不下先换个方向、再一点点
// 缩字；最小字号都放不下就整轮停止，后面的词只会更小。
function layout(words: GroupWordCloudWord[], startSize: number): PlacedWord[] {
  const random = seededRandom(words);
  const grid = new Occupancy();
  const result: PlacedWord[] = [];
  let size = startSize;
  let lastCount = words[0].count;
  for (const word of words) {
    if (word.count <= 0) continue;
    size = Math.round((relativeScaling * (word.count / lastCount) + 1 - relativeScaling) * size);
    let vertical = random() >= preferHorizontal;
    let triedFlip = false;
    let glyph: Glyph | null = null;
    let spot: [number, number] | null = null;
    while (size >= minFont) {
      glyph = glyphFor(word.text, size, vertical);
      if (glyph) spot = grid.sample(glyph.w + margin, glyph.h + margin, random);
      if (spot) break;
      if (!triedFlip) {
        vertical = !vertical;
        triedFlip = true;
      } else {
        size -= sizeStep(size);
        vertical = false;
      }
    }
    if (!spot || !glyph) break;
    const left = spot[0] + margin / 2;
    const top = spot[1] + margin / 2;
    grid.mark(glyph, left, top);
    const x = left + glyph.originX;
    const y = top + glyph.originY;
    result.push({
      text: word.text,
      count: word.count,
      size,
      color: viridisColor(random()),
      transform: vertical ? `translate(${x} ${y}) rotate(-90)` : `translate(${x} ${y})`,
    });
    lastCount = word.count;
  }
  return result;
}

// 大字号一次缩 5%，小字号一次缩 1px：大字试错次数少，小字照样能贴着缝塞进去。
function sizeStep(size: number): number {
  return Math.max(1, Math.floor(size / 20));
}

const placed = computed<PlacedWord[]>(() => {
  const words = props.cloud.words;
  if (words.length === 0) return [];
  // 起始字号先试排前两个词：从画布高度起缩到放得下，再取调和平均，免得头一个
  // 词独占半张图。
  const trial = layout(words.slice(0, 2), height);
  if (trial.length === 0) return [];
  const start = trial.length > 1 ? Math.floor((2 * trial[0].size * trial[1].size) / (trial[0].size + trial[1].size)) : trial[0].size;
  return layout(words, start);
});
</script>

<style scoped>
.wordcloud-svg {
  width: 100%;
  height: auto;
  display: block;
  background: #fff;
  border-radius: 8px;
}

.wordcloud-word {
  font-family: "PingFang SC", "Noto Sans CJK SC", "Microsoft YaHei", "Source Han Sans SC", sans-serif;
  cursor: default;
}

.wordcloud-legend,
.wordcloud-empty {
  margin: 0;
  font-size: 13px;
}
</style>
