// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import type {
  VoiceEngineID,
  VoiceEngineSettings,
  VoiceEngineSnapshot,
  VoiceEngineStatus,
  VoicePackItem,
  VoiceSlotBindingSummary
} from "../api";

interface InstallProgressSim {
  startedAt: number;
  durationMs: number;
  totalBytes: number;
  tier?: string;
}

let demoSettings: VoiceEngineSettings = {
  mirror_mode: "auto",
  idle_timeout_minutes: 8,
  whisper_tier: "small",
  active_voice_id: "voice_demo_diana"
};

let demoVoices: VoicePackItem[] = [
  {
    id: "voice_demo_diana",
    name: "Diana 默认元气猫娘音",
    prompt_text: "主人晚上好呀，今天想听我唱哪首歌喵？",
    duration_seconds: 6.4,
    size_bytes: 307_244,
    created_at: new Date(Date.now() - 86_400_000).toISOString()
  }
];

let demoBindings: VoiceSlotBindingSummary[] = [
  { bot_id: "bot-onebot", bot_name: "Diana (QQ)", tts_profile: "builtin:cosyvoice", stt_profile: "builtin:whisper-cli" },
  { bot_id: "bot-telegram", bot_name: "Diana (Telegram)", tts_profile: "builtin:edge-tts", stt_profile: "" }
];

const installedWhisperTiers = new Set<string>(["small"]);
const installedPythonEngines = new Set<VoiceEngineID>(["cosyvoice"]);
const runningEngines = new Map<VoiceEngineID, { pid: number; sleepAt: string }>();
const installSims = new Map<VoiceEngineID, InstallProgressSim>();

function buildDemoSnapshot(): VoiceEngineSnapshot {
  const now = Date.now();
  for (const [engine, sim] of installSims.entries()) {
    if (now - sim.startedAt >= sim.durationMs) {
      installSims.delete(engine);
      if (engine === "whisper") {
        const tier = sim.tier || demoSettings.whisper_tier;
        installedWhisperTiers.add(tier);
        demoSettings = { ...demoSettings, whisper_tier: tier };
      } else {
        installedPythonEngines.add(engine);
      }
    }
  }

  const whisperSim = installSims.get("whisper");
  const whisperProgress = whisperSim ? Math.min(99, Math.max(8, Math.round(((now - whisperSim.startedAt) / whisperSim.durationMs) * 100))) : 0;

  const whisperEngine: VoiceEngineStatus = {
    id: "whisper",
    name: "Whisper 本地语音识别",
    role: "stt",
    summary: "基于 whisper.cpp 的离线语音转文字，群聊与私聊语音零费用转写，按单次命令运行不常驻占显存。",
    vram_hint: "按次运行 · 0 常驻显存",
    state: whisperSim ? "installing" : installedWhisperTiers.size > 0 ? "ready" : "not_installed",
    installed: installedWhisperTiers.size > 0,
    daemon_managed: false,
    stage: whisperSim ? `正在从镜像流式拉取 ggml-${whisperSim.tier || "small"}.bin` : undefined,
    downloaded_bytes: whisperSim ? Math.round((whisperSim.totalBytes * whisperProgress) / 100) : undefined,
    total_bytes: whisperSim?.totalBytes,
    percent: whisperSim ? whisperProgress : undefined,
    disk_bytes: Array.from(installedWhisperTiers).reduce((sum, id) => sum + (id === "tiny" ? 77_704_715 : id === "turbo" ? 574_041_195 : 487_601_967), 0),
    binary_ready: true,
    binary_source: "托管目录",
    selected_tier: demoSettings.whisper_tier,
    tiers: [
      {
        id: "tiny",
        label: "Tiny（极速轻量 · 约 78 MB）",
        file_name: "ggml-tiny.bin",
        approx_bytes: 77_704_715,
        description: "CPU 也能毫秒级出字，适合低配机器或短语音指令。",
        installed: installedWhisperTiers.has("tiny"),
        size_bytes: installedWhisperTiers.has("tiny") ? 77_704_715 : 0,
        active: demoSettings.whisper_tier === "tiny"
      },
      {
        id: "small",
        label: "Small（均衡推荐 · 约 488 MB）",
        file_name: "ggml-small.bin",
        approx_bytes: 487_601_967,
        description: "中文与多语种日常语音识别准确度与速度最均衡。",
        installed: installedWhisperTiers.has("small"),
        size_bytes: installedWhisperTiers.has("small") ? 487_601_967 : 0,
        active: demoSettings.whisper_tier === "small"
      },
      {
        id: "turbo",
        label: "Turbo（高精度旗舰 · 约 574 MB）",
        file_name: "ggml-large-v3-turbo-q5_0.bin",
        approx_bytes: 574_041_195,
        description: "Large-v3-Turbo Q5 量化版，接近旗舰准确率且推理速度提升数倍。",
        installed: installedWhisperTiers.has("turbo"),
        size_bytes: installedWhisperTiers.has("turbo") ? 574_041_195 : 0,
        active: demoSettings.whisper_tier === "turbo"
      }
    ]
  };

  function buildPythonStatus(id: "cosyvoice" | "seedvc", name: string, role: "tts" | "sing", summary: string, vram: string, approxBytes: number): VoiceEngineStatus {
    const sim = installSims.get(id);
    const pct = sim ? Math.min(99, Math.max(6, Math.round(((now - sim.startedAt) / sim.durationMs) * 100))) : 0;
    const installed = installedPythonEngines.has(id);
    const runInfo = runningEngines.get(id);
    const state = sim ? "installing" : runInfo ? "running" : installed ? "sleeping" : "not_installed";
    return {
      id,
      name,
      role,
      summary,
      vram_hint: vram,
      state,
      installed,
      daemon_managed: true,
      stage: sim ? (pct < 40 ? "正在由独立 uv 配置 Python 3.10 与 MPS/CUDA 环境" : `正在拉取 ${name} 权重`) : undefined,
      downloaded_bytes: sim ? Math.round((sim.totalBytes * pct) / 100) : undefined,
      total_bytes: sim?.totalBytes,
      percent: sim ? pct : undefined,
      device: runInfo ? "mps" : undefined,
      pid: runInfo?.pid,
      idle_sleep_at: runInfo?.sleepAt,
      disk_bytes: installed ? approxBytes : 0
    };
  }

  return {
    root_dir: "~/.local/share/diana/voice-engines",
    platform: "darwin/arm64",
    settings: { ...demoSettings },
    engines: [
      whisperEngine,
      buildPythonStatus(
        "cosyvoice",
        "CosyVoice 2 零样本语音",
        "tts",
        "阿里通义开源 0.5B 零样本语音合成：上传 3～15 秒角色干音即可复刻说话，无需预训练。",
        "约 2～3 GB 显存 / 统一内存",
        2_180_000_000
      ),
      buildPythonStatus(
        "seedvc",
        "Seed-VC 零样本 AI 翻唱",
        "sing",
        "内置 Demucs 人声伴奏分离 + Seed-VC 44.1kHz F0 歌声转换：点歌自动用机器人自己的音色翻唱。",
        "约 4～6 GB 显存 / 统一内存",
        1_640_000_000
      )
    ],
    voices: [...demoVoices],
    slot_bindings: demoBindings.map((item) => ({ ...item }))
  };
}

function buildDemoChimeWAV(): ArrayBuffer {
  const sampleRate = 24000;
  const seconds = 1.2;
  const totalSamples = Math.floor(sampleRate * seconds);
  const buffer = new ArrayBuffer(44 + totalSamples * 2);
  const view = new DataView(buffer);
  const writeStr = (offset: number, str: string) => {
    for (let i = 0; i < str.length; i++) view.setUint8(offset + i, str.charCodeAt(i));
  };
  writeStr(0, "RIFF");
  view.setUint32(4, 36 + totalSamples * 2, true);
  writeStr(8, "WAVEfmt ");
  view.setUint32(16, 16, true);
  view.setUint16(20, 1, true);
  view.setUint16(22, 1, true);
  view.setUint32(24, sampleRate, true);
  view.setUint32(28, sampleRate * 2, true);
  view.setUint16(32, 2, true);
  view.setUint16(34, 16, true);
  writeStr(36, "data");
  view.setUint32(40, totalSamples * 2, true);
  for (let i = 0; i < totalSamples; i++) {
    const t = i / sampleRate;
    const env = Math.exp(-t * 2.5);
    const sample = 0.35 * env * (Math.sin(2 * Math.PI * 523.25 * t) + 0.6 * Math.sin(2 * Math.PI * 659.25 * t));
    view.setInt16(44 + i * 2, Math.max(-32768, Math.min(32767, Math.round(sample * 32767))), true);
  }
  return buffer;
}

function jsonResp(data: unknown, status = 200): Response {
  return new Response(JSON.stringify(data), {
    status,
    headers: { "Content-Type": "application/json" }
  });
}

export function voiceEngineDemoResponse(
  path: string,
  method: string,
  body: Record<string, unknown>,
  init?: RequestInit
): Response | undefined {
  if (path === "/api/llm/voice-engines" && method === "GET") {
    return jsonResp(buildDemoSnapshot());
  }
  if (path === "/api/llm/voice-engines/settings" && method === "POST") {
    demoSettings = {
      mirror_mode: (body.mirror_mode as VoiceEngineSettings["mirror_mode"]) || demoSettings.mirror_mode,
      idle_timeout_minutes: Number(body.idle_timeout_minutes) || demoSettings.idle_timeout_minutes,
      whisper_tier: String(body.whisper_tier || demoSettings.whisper_tier),
      active_voice_id: body.active_voice_id !== undefined ? String(body.active_voice_id) : demoSettings.active_voice_id
    };
    return jsonResp(buildDemoSnapshot());
  }
  if (path === "/api/llm/voice-engines/action" && method === "POST") {
    const engine = String(body.engine || "") as VoiceEngineID;
    const action = String(body.action || "");
    const tier = body.tier ? String(body.tier) : undefined;
    if (action === "install") {
      const total = engine === "whisper" ? (tier === "tiny" ? 77_704_715 : tier === "turbo" ? 574_041_195 : 487_601_967) : engine === "cosyvoice" ? 2_180_000_000 : 1_640_000_000;
      installSims.set(engine, { startedAt: Date.now(), durationMs: 3200, totalBytes: total, tier });
    } else if (action === "cancel") {
      installSims.delete(engine);
    } else if (action === "uninstall") {
      installSims.delete(engine);
      runningEngines.delete(engine);
      if (engine === "whisper") installedWhisperTiers.clear();
      else installedPythonEngines.delete(engine);
    } else if (action === "wakeup") {
      runningEngines.set(engine, {
        pid: 48210 + (engine === "cosyvoice" ? 1 : 2),
        sleepAt: new Date(Date.now() + demoSettings.idle_timeout_minutes * 60_000).toISOString()
      });
    } else if (action === "sleep") {
      runningEngines.delete(engine);
    }
    return jsonResp(buildDemoSnapshot());
  }
  if (path === "/api/llm/voice-engines/voices" && method === "POST") {
    const fd = init?.body instanceof FormData ? init.body : null;
    const file = fd?.get("file");
    const name = String(fd?.get("name") || "新上传角色声线").trim();
    const promptText = String(fd?.get("prompt_text") || "").trim();
    const sizeBytes = file instanceof File ? file.size : 245_760;
    const id = `voice_${Date.now().toString(36)}`;
    const pack: VoicePackItem = {
      id,
      name,
      prompt_text: promptText || undefined,
      duration_seconds: 5.2,
      size_bytes: sizeBytes || 245_760,
      created_at: new Date().toISOString()
    };
    demoVoices = [...demoVoices, pack];
    if (!demoSettings.active_voice_id) demoSettings.active_voice_id = id;
    return jsonResp(buildDemoSnapshot());
  }
  if (path === "/api/llm/voice-engines/voices/delete" && method === "POST") {
    const id = String(body.id || "");
    demoVoices = demoVoices.filter((item) => item.id !== id);
    if (demoSettings.active_voice_id === id) {
      demoSettings.active_voice_id = demoVoices[0]?.id ?? "";
    }
    return jsonResp(buildDemoSnapshot());
  }
  if (path.startsWith("/api/llm/voice-engines/voices/") && path.endsWith("/audio") && method === "GET") {
    return new Response(buildDemoChimeWAV(), {
      status: 200,
      headers: { "Content-Type": "audio/wav" }
    });
  }
  if (path === "/api/llm/voice-engines/apply-slot" && method === "POST") {
    const engine = String(body.engine || "") as VoiceEngineID;
    demoBindings = demoBindings.map((item) =>
      engine === "whisper"
        ? { ...item, stt_profile: "builtin:whisper-cli" }
        : engine === "cosyvoice"
          ? { ...item, tts_profile: "builtin:cosyvoice" }
          : item
    );
    return jsonResp(buildDemoSnapshot());
  }
  if (path === "/api/llm/voice-engines/test" && method === "POST") {
    const fd = init?.body instanceof FormData ? init.body : null;
    const engine = String(fd?.get("engine") || body.engine || "") as VoiceEngineID;
    const bytes = new Uint8Array(buildDemoChimeWAV());
    let binary = "";
    for (let i = 0; i < bytes.length; i++) binary += String.fromCharCode(bytes[i]);
    const audioBase64 = btoa(binary);
    if (engine === "whisper") {
      return jsonResp({
        engine,
        ok: true,
        duration_ms: 420,
        detail: `ggml-${demoSettings.whisper_tier === "turbo" ? "large-v3-turbo-q5_0" : demoSettings.whisper_tier}.bin`,
        transcript: "主人晚上好呀，今天想听我唱哪首歌喵？（演示模拟转写）"
      });
    }
    runningEngines.set(engine, {
      pid: 48210 + (engine === "cosyvoice" ? 1 : 2),
      sleepAt: new Date(Date.now() + demoSettings.idle_timeout_minutes * 60_000).toISOString()
    });
    return jsonResp({
      engine,
      ok: true,
      duration_ms: engine === "cosyvoice" ? 1380 : 2860,
      device: "mps",
      detail: engine === "cosyvoice" ? "已生成 56.3 KB 试听音频（演示）" : "已生成 56.3 KB 翻唱试听（演示）",
      audio_base64: audioBase64,
      media_type: "audio/wav"
    });
  }
  return undefined;
}
