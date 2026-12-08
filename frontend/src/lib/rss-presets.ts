// 订阅表单里点选即用的内置新闻源。每个地址都实际抓过、确认在更新；
// 不放时政类来源，群里推这些容易触发平台审核。

export interface RSSPresetSource {
  name: string;
  url: string;
  /** 英文来源：选了它，快捷规则默认带上翻译。 */
  english?: boolean;
}

export interface RSSPresetTopic {
  id: string;
  label: string;
  sources: RSSPresetSource[];
}

export const rssPresetTopics: RSSPresetTopic[] = [
  {
    id: "tech",
    label: "科技数码",
    sources: [
      { name: "IT之家", url: "https://www.ithome.com/rss/" },
      { name: "少数派", url: "https://sspai.com/feed" },
      { name: "爱范儿", url: "https://www.ifanr.com/feed" },
      { name: "极客公园", url: "https://www.geekpark.net/rss" },
      { name: "Solidot", url: "https://www.solidot.org/index.rss" },
      { name: "小众软件", url: "https://www.appinn.com/feed/" },
    ],
  },
  {
    id: "dev",
    label: "开发者",
    sources: [
      { name: "Hacker News 首页", url: "https://hnrss.org/frontpage", english: true },
      { name: "V2EX 最热", url: "https://www.v2ex.com/feed/tab/hot.xml" },
      { name: "阮一峰的网络日志", url: "https://www.ruanyifeng.com/blog/atom.xml" },
      { name: "开源中国资讯", url: "https://www.oschina.net/news/rss" },
      { name: "InfoQ 中文", url: "https://www.infoq.cn/feed" },
      { name: "GitHub Blog", url: "https://github.blog/feed/", english: true },
    ],
  },
  {
    id: "ai",
    label: "AI 动态",
    sources: [
      { name: "量子位", url: "https://www.qbitai.com/feed" },
      { name: "OpenAI News", url: "https://openai.com/news/rss.xml", english: true },
      { name: "Google DeepMind", url: "https://deepmind.google/blog/rss.xml", english: true },
      { name: "Hugging Face Blog", url: "https://huggingface.co/blog/feed.xml", english: true },
      { name: "Simon Willison", url: "https://simonwillison.net/atom/everything/", english: true },
    ],
  },
  {
    id: "game",
    label: "游戏动漫",
    sources: [
      { name: "机核", url: "https://www.gcores.com/rss" },
      { name: "游研社", url: "https://www.yystv.cn/rss/feed" },
      { name: "Anime News Network", url: "https://www.animenewsnetwork.com/news/rss.xml", english: true },
    ],
  },
  {
    id: "global",
    label: "海外科技",
    sources: [
      { name: "The Verge", url: "https://www.theverge.com/rss/index.xml", english: true },
      { name: "TechCrunch", url: "https://techcrunch.com/feed/", english: true },
      { name: "Ars Technica", url: "https://feeds.arstechnica.com/arstechnica/index", english: true },
    ],
  },
];

const presetByURL = new Map(rssPresetTopics.flatMap((topic) => topic.sources.map((source) => [source.url, source] as const)));

export function rssPresetByURL(url: string): RSSPresetSource | undefined {
  return presetByURL.get(url.trim());
}

export interface RSSRuleTemplate {
  id: string;
  label: string;
  mode: "all" | "llm";
  prompt: string;
}

const translateClause = "英文内容翻译成简体中文。";

// 快捷规则：点一下填好推送方式和规则文字，之后照样能改。
export function rssRuleTemplates(hasEnglish: boolean): RSSRuleTemplate[] {
  const translate = hasEnglish ? translateClause : "";
  return [
    { id: "important", label: "只推重要的", mode: "llm", prompt: `只推送值得群友讨论的重要新闻：重大产品发布、行业大事、引发广泛关注的事件。软文、促销、招聘、日常小更新不推。${translate}` },
    { id: "summary", label: "翻译并总结", mode: "llm", prompt: "只推送重要新闻。翻译成简体中文，用三句话总结要点，附原文链接。" },
    { id: "ai", label: "只推 AI 相关", mode: "llm", prompt: `只推送和人工智能、大模型、AI 产品相关的新闻，其余不推。${translate}` },
    { id: "all", label: "全部推送", mode: "all", prompt: "" },
  ];
}

export const rssIntervalOptions = [
  { value: 5 * 60, label: "5 分钟" },
  { value: 15 * 60, label: "15 分钟" },
  { value: 30 * 60, label: "30 分钟" },
  { value: 60 * 60, label: "1 小时" },
  { value: 3 * 3600, label: "3 小时" },
  { value: 6 * 3600, label: "6 小时" },
  { value: 12 * 3600, label: "12 小时" },
  { value: 86400, label: "每天" },
  { value: 7 * 86400, label: "每周" },
];
