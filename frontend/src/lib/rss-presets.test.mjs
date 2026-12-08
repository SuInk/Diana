import {test} from 'node:test';
import assert from 'node:assert/strict';
import {rssIntervalOptions, rssPresetByURL, rssPresetTopics, rssRuleTemplates} from './rss-presets.ts';

test('内置新闻源地址唯一、都是 https，能按地址反查名字', () => {
  const urls = rssPresetTopics.flatMap((topic) => topic.sources.map((source) => source.url));
  assert.equal(new Set(urls).size, urls.length);
  for (const url of urls) assert.match(url, /^https:\/\//);
  assert.equal(rssPresetByURL(' https://sspai.com/feed ')?.name, '少数派');
});

test('选了英文来源时快捷规则带上翻译，全部推送不写规则', () => {
  const zh = rssRuleTemplates(false), en = rssRuleTemplates(true);
  assert.ok(!zh.find((item) => item.id === 'important').prompt.includes('翻译'));
  assert.ok(en.find((item) => item.id === 'important').prompt.includes('翻译成简体中文'));
  const all = en.find((item) => item.id === 'all');
  assert.equal(all.mode, 'all');
  assert.equal(all.prompt, '');
});

test('检查周期选项都在后端允许的 5 分钟到 365 天之间', () => {
  for (const option of rssIntervalOptions) assert.ok(option.value >= 300 && option.value <= 365 * 86400);
});
