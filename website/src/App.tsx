import { useEffect, useState, type ReactNode } from "react";
import {
  Bot, Boxes, CalendarClock, Container, Download, EyeOff, KeyRound, ListChecks, Mic, Moon, Network, Play, Plug, RefreshCw,
  Server, ShieldCheck, Share2, SquareTerminal, Sun, Waypoints, type LucideIcon,
} from "lucide-react";
import { FeatureDemos, type DemoMode } from "./Demos";
import { CopyCommand, DownloadPicker } from "./Download";

const repository = "https://github.com/Hello-CTF/NexTerm";
const blob = `${repository}/blob/master`;
const mcpCommand = 'claude mcp add --transport http nexterm http://127.0.0.1:47821/mcp --header "Authorization: Bearer <token>"';
type Language = "zh" | "en";
type Theme = "dark" | "light";
type Item = [title: string, text: string];

type FeatureId = "persistent" | "ai" | "tools" | "ops" | "kube" | "devices" | "selfhost";
const features: { id: FeatureId; icon: LucideIcon; demo?: DemoMode; size: "large" | "small" | "wide" }[] = [
  { id: "persistent", icon: SquareTerminal, demo: "background", size: "large" },
  { id: "ai", icon: Bot, demo: "ai", size: "large" },
  { id: "tools", icon: ListChecks, demo: "history", size: "small" },
  { id: "ops", icon: Container, demo: "files", size: "small" },
  { id: "kube", icon: Boxes, demo: "kube", size: "small" },
  { id: "devices", icon: Share2, demo: "diagnostics", size: "wide" },
  { id: "selfhost", icon: Server, size: "wide" },
];
const aiIcons: LucideIcon[] = [ListChecks, CalendarClock, Bot, Plug, Mic, EyeOff];
const kubeIcons: LucideIcon[] = [Waypoints, ShieldCheck, Boxes];
const securityIcons: LucideIcon[] = [KeyRound, RefreshCw, ShieldCheck, Network];

const copy = {
  zh: {
    meta: {
      title: "NexTerm - 开源、可自托管的终端与运维工作台",
      description: "NexTerm 是开源、可自托管的终端与运维工作台：断网不丢的持久终端，动手前先确认的 AI 助手，文件、Docker、数据库和 Kubernetes 都在一个窗口里。支持 Windows、macOS、Linux、iOS 和 Android。",
    },
    nav: { features: "功能", ai: "AI", security: "安全", download: "下载", faq: "FAQ" }, navLabel: "页面导航",
    home: "NexTerm 首页", themeDark: "切换到浅色主题", themeLight: "切换到深色主题", language: "EN", languageLabel: "Switch to English",
    eyebrow: "开源 · MIT · 可自托管",
    heroLead: "断线不丢的终端，", heroAccent: "不用切窗口的运维",
    intro: "NexTerm 是开源、可自托管的终端与运维工作台。持久终端断网后照常运行，AI 助手动手之前先问你，文件、容器、数据库和 Kubernetes 都在手边。",
    download: "下载 NexTerm", source: "在 GitHub 查看",
    platforms: "Windows · macOS · Linux · iOS / iPadOS · Android · 自托管服务端",
    connectionsLabel: "支持的连接",
    connections: ["SSH", "WinRM", "Telnet", "本机终端", "Docker", "Kubernetes", "受管设备", "RDP", "VNC"],
    featuresKicker: "功能", featuresTitle: "常用的运维工具，都在这里",
    features: {
      persistent: ["持久终端", "关掉标签、退出 App、断网，终端都照常运行。回来在「后台会话」接管，离开期间的输出一行不少；换一台已登录的设备也能接着用。"],
      ai: ["AI 助手", "读终端、文件、容器和集群的上下文来排查问题。要执行命令或改文件时，先把命令或 diff 给你看，你点头才动手。"],
      tools: ["终端工具与回放", "命令块、历史搜索、时间轴回放、命令广播、分屏与布局模板。已同步的历史可以生成限时回放链接，对方不用登录（需要自托管服务端和 HTTPS）。"],
      ops: ["文件、容器与数据库", "远程文件直接编辑，图片、PDF、音视频、Markdown 就地预览。Docker 与 Compose、MySQL / PostgreSQL / Redis、端口转发和主机诊断都不用另开工具。"],
      kube: ["Kubernetes", "k9s 风格的集群标签页：看 YAML、事件和 Pod 日志，进 exec Shell，扩缩容、滚动重启。一个总览看全所有集群，Helm release 可查看和卸载。"],
      devices: ["设备与分享", "一行命令接入设备，CPU、内存、磁盘超阈值或离线时提醒你。终端可以多端同时操作，也可以分享成限时链接，默认只读，随时吊销。"],
      selfhost: ["自托管", "一条命令部署到自己的服务器：多用户、TOTP 双因素认证、审计日志、加密同步。数据库用 SQLite、PostgreSQL、MySQL 或 MariaDB。"],
    } as Record<FeatureId, Item>,
    seeDemo: "看演示",
    aiKicker: "AI 助手", aiTitle: "先问你，再动手", aiText: "AI 助手在当前主机上实际排查，而不是只贴一段建议。每一步执行了什么，都看得到。",
    aiPoints: [
      ["确认与授权", "写操作先展示命令或 diff。信得过的主机和路径可以限时授权，免去逐条确认。"],
      ["计划、定时、记忆", "计划模式先出方案再执行；定时任务按计划巡检；长期记忆记住你的环境约定。"],
      ["模型自选", "任意 OpenAI 兼容接口，或通过 Anthropic Messages API 接入 Claude。内置 DeepSeek、Kimi、GLM、Ollama 预设。"],
      ["MCP 服务器", "让 Claude Code 等 MCP 客户端调用 NexTerm 的工具。默认关闭，每个令牌限定范围，需要确认的操作仍在 NexTerm 里等你点头。"],
      ["语音输入", "在 AI 输入框或终端里直接说。支持 OpenAI 兼容转写接口、Qwen3-ASR、豆包、Deepgram、AssemblyAI；在终端里只插入文字，默认不执行。"],
      ["信息脱敏", "可选的本地模型在内容发给 AI 服务前替换敏感信息。默认关闭，需先下载模型（约 147 MB）；图片不脱敏。"],
    ] as Item[],
    mcpCaption: "在「设置 → MCP 服务器」创建令牌后，Claude Code 一条命令即可接入：",
    kubeKicker: "Kubernetes", kubeTitle: "集群不用再开一个终端",
    kubeText: "集群和主机放在同一个工作区里，常用操作不必切回 kubectl。",
    kubePoints: [
      ["三种连接方式", "直连、经代理或经 SSH 跳板机连接集群；总览一行一个集群，可达性、就绪节点、未运行的 Pod 和告警一目了然。"],
      ["权限与确认", "RBAC 不允许的操作直接置灰；生产集群上的修改、exec 和端口转发要输入确认，并写入审计日志。"],
      ["Helm release", "查看传入值、清单和版本差异，按计划卸载。不运行 hook，也不回滚。"],
    ] as Item[],
    kubeNote: "kubeconfig 的 exec 插件和到 Pod / Service 的端口转发仅限桌面 App。",
    securityKicker: "安全", securityTitle: "做了什么，没做什么，都写清楚",
    security: [
      ["凭据", "桌面和移动端用保护密码或系统级保护（DPAPI / Keychain）加密保存，移动端支持生物识别。保护密码忘了，已保存的凭据无法恢复。"],
      ["同步", "数据在客户端加密，服务端只存密文。但默认不是端到端加密：登录时密码会发给服务端，请只登录你信任的服务端，并使用 HTTPS。2.1 版的账号可在 App 中开启端到端加密（预览，默认关闭）；2.1 版目前是候选版本，尚未提供 iPhone 和 iPad 版。"],
      ["更新", "桌面版安装更新前验证 Minisign 签名。Windows 安装包没有 Authenticode 代码签名，首次运行会提示未知发布者。"],
      ["服务端出站", "多用户服务端替账号发起的连接会逐个检查地址：云元数据地址始终拒绝，服务器本机默认拒绝，由管理员放行。"],
    ] as Item[],
    securityMore: "完整的安全说明",
    platformKicker: "下载", platformTitle: "装在电脑上，带在手机里，或部署到自己的服务器",
    faqKicker: "FAQ", faqTitle: "常见问题",
    faq: [
      ["关掉 App，终端还在吗？", "持久终端还在。桌面的本机终端，以及开启了持久终端的 SSH 主机和受管设备，都会在后台继续运行，回来在「后台会话」接管即可。\n临时终端断开就结束：Telnet 始终是临时终端；持久终端组件没就绪时新开的也是，标签上会注明。WinRM 终端随关闭结束。"],
      ["AI 会自己改我的服务器吗？", "默认不会。执行命令、写文件之前会先展示命令或 diff，等你允许。只有你按主机和路径授予的权限，或你自己调高的权限模式，才会跳过确认。"],
      ["发给模型的内容能脱敏吗？", "能，但需要自己开启：在「设置 → AI 信息脱敏」下载本地模型（约 147 MB）后启用。识别可能有遗漏，图片不会脱敏。"],
      ["同步是端到端加密吗？", "默认不是。数据在客户端加密，服务端只存密文；但登录时密码会发给服务端，运营者可以据此解密。请只登录你信任的服务端，并使用 HTTPS。\n2.1 版的账号可以在 App 中开启端到端加密。2.1 版目前以候选版本提供（RC 更新通道），iPhone 和 iPad 暂无候选版本；稳定的 2.0 版没有这项功能。这是预览功能，尚未经过外部密码学专家审查，请先用测试账号试用。开启后服务端无法读取同步数据，浏览器只能管理账号；账号密钥和所有设备都丢失时，数据无法恢复。"],
      ["一定要部署服务端吗？", "不用，桌面 App 单独就能用。多设备同步、受管设备、分享和回放链接、浏览器访问，才需要自托管服务端。"],
      ["手机和平板上能用吗？", "iOS / iPadOS 版已上架 App Store；Android 版（arm64，Android 8.0 及以上）可直接下载 APK 安装。移动端没有本机终端，可以连接 SSH 主机和受管设备，同样支持持久终端。在终端里长按即可选择文字，复制、粘贴或交给 AI；其他操作在终端工具栏的「⋯」菜单里。"],
      ["App Store 版和 TestFlight 版装哪个？", "日常使用装 App Store 版。想提前用上新功能、愿意反馈问题，再加入 TestFlight。"],
      ["怎么让 Claude Code 用上 NexTerm？", "在「设置 → MCP 服务器」开启并创建令牌，把卡片里的命令或配置复制到客户端。令牌范围可选「只读」「操作（始终确认）」或「完整（遵循 AI 权限）」。"],
      ["升级 2.0 后，服务端连不上 localhost 的 Ollama 了？", "多用户服务端现在默认拒绝连接服务器本机。请超级管理员开启「允许连接服务器主机」。桌面和移动 App 不受影响。"],
    ] as Item[],
    footer: {
      product: "产品", docs: "文档", project: "项目",
      download: "下载", releases: "版本发布", issues: "问题反馈",
      featuresDoc: "功能说明", securityDoc: "安全说明", agentDoc: "设备接入", serverDoc: "服务端部署",
      privacy: "隐私政策", license: "MIT License",
      languages: "界面语言：简体中文、繁體中文、English、日本語、한국어、Deutsch、Français、Español、Русский",
    },
  },
  en: {
    meta: {
      title: "NexTerm - Open source, self-hostable terminal and ops workbench",
      description: "NexTerm is an open source, self-hostable terminal and ops workbench: persistent terminals that survive disconnects, an AI assistant that asks before it acts, and files, Docker, databases, and Kubernetes in one window. For Windows, macOS, Linux, iOS, and Android.",
    },
    nav: { features: "Features", ai: "AI", security: "Security", download: "Download", faq: "FAQ" }, navLabel: "Page navigation",
    home: "NexTerm home", themeDark: "Switch to light theme", themeLight: "Switch to dark theme", language: "中", languageLabel: "切换到中文",
    eyebrow: "Open source · MIT · Self-hostable",
    heroLead: "Terminals that survive disconnects.", heroAccent: "Ops that stay in one window.",
    intro: "NexTerm is an open source, self-hostable terminal and ops workbench. Persistent terminals keep running when the network drops, the AI assistant asks before it changes anything, and files, containers, databases, and Kubernetes are a tab away.",
    download: "Download NexTerm", source: "View on GitHub",
    platforms: "Windows · macOS · Linux · iOS / iPadOS · Android · self-hosted server",
    connectionsLabel: "Supported connections",
    connections: ["SSH", "WinRM", "Telnet", "Local shell", "Docker", "Kubernetes", "Managed devices", "RDP", "VNC"],
    featuresKicker: "Features", featuresTitle: "The tools you reach for, in one place",
    features: {
      persistent: ["Persistent terminals", "Close the tab, quit the app, or lose the network, and the terminal keeps running. Take it over from Background sessions with the output you missed, or pick it up on another signed-in device."],
      ai: ["AI assistant", "Reads terminal, file, container, and cluster context to track a problem down. Before it runs a command or edits a file, it shows you the command or diff and waits for your approval."],
      tools: ["Terminal tools and replay", "Command blocks, history search, timeline replay, broadcast, splits, and layout templates. Synced history can become an expiring replay link that needs no sign-in (requires a self-hosted server over HTTPS)."],
      ops: ["Files, containers, databases", "Edit remote files in place and preview images, PDF, audio/video, and Markdown. Docker and Compose, MySQL / PostgreSQL / Redis, port forwarding, and host diagnostics need no extra tool."],
      kube: ["Kubernetes", "A k9s-style cluster tab: YAML, events, Pod logs, exec shells, scaling, and rolling restarts. One overview covers every cluster, and Helm releases can be inspected and uninstalled."],
      devices: ["Devices and sharing", "Enroll a device with one command and get alerted on CPU, memory, disk, or downtime. Several devices can work in one terminal, or share it as an expiring link that is read-only by default and revocable."],
      selfhost: ["Self-hosted", "One command puts it on your own server: multi-user accounts, TOTP, audit logs, and encrypted sync, on SQLite, PostgreSQL, MySQL, or MariaDB."],
    } as Record<FeatureId, Item>,
    seeDemo: "See the demo",
    aiKicker: "AI assistant", aiTitle: "It asks first, then acts", aiText: "The assistant investigates on the host itself instead of pasting advice, and every step it takes is visible.",
    aiPoints: [
      ["Approvals and grants", "Writes show the command or diff first. Hosts and paths you trust can be granted for a set time to skip the prompt."],
      ["Plans, schedules, memory", "Plan mode proposes before it acts, scheduled tasks run routine checks, and long-term memory keeps your conventions."],
      ["Bring your own model", "Any OpenAI-compatible endpoint, or Claude through the Anthropic Messages API, with DeepSeek, Kimi, GLM, and Ollama presets."],
      ["MCP server", "Let MCP clients such as Claude Code call NexTerm's tools. Off by default, each token is scoped, and actions that need approval still wait for you in NexTerm."],
      ["Voice input", "Speak into the AI input box or a terminal. Works with OpenAI-compatible transcription, Qwen3-ASR, Doubao, Deepgram, and AssemblyAI; in a terminal the text is inserted, not run, by default."],
      ["Data masking", "An optional local model replaces sensitive text before it reaches the AI service. Off by default, needs a model download (about 147 MB), and images are not masked."],
    ] as Item[],
    mcpCaption: "Create a token in Settings → MCP server, then add NexTerm to Claude Code with one command:",
    kubeKicker: "Kubernetes", kubeTitle: "Clusters without another terminal",
    kubeText: "Clusters sit in the same workspace as your hosts, so everyday operations don't send you back to kubectl.",
    kubePoints: [
      ["Three ways to connect", "Connect directly, through a proxy, or through an SSH jump host. The overview gives each cluster one row: reachability, ready nodes, Pods not running, and warnings."],
      ["Permissions and confirmation", "Actions RBAC forbids are disabled; on production clusters, changes, exec, and port forwards need a typed confirmation and are audited."],
      ["Helm releases", "Inspect values, manifests, and revision diffs, and uninstall from a reviewed plan. No hooks are run and no rollbacks are offered."],
    ] as Item[],
    kubeNote: "kubeconfig exec plugins and Pod / Service port forwards are desktop-only.",
    securityKicker: "Security", securityTitle: "What it does, and what it doesn't",
    security: [
      ["Credentials", "Desktop and mobile store credentials under a protection password or OS protection (DPAPI / Keychain), with biometrics on mobile. A forgotten protection password cannot be recovered."],
      ["Sync", "Data is encrypted on the client and the server stores only ciphertext. By default it is not end-to-end encrypted: your password reaches the server at sign-in, so use only a server you trust, over HTTPS. With version 2.1, at present a release candidate and not yet available for iPhone and iPad, an account can turn on end-to-end encryption in the app (Preview, off by default)."],
      ["Updates", "Desktop updates are verified against a Minisign signature before install. The Windows installer has no Authenticode signature, so the first run shows an unknown-publisher prompt."],
      ["Server egress", "A multi-user server checks every address it connects to for an account: cloud metadata addresses are always refused, and the server host itself is refused until an administrator allows it."],
    ] as Item[],
    securityMore: "Full security notes",
    platformKicker: "Download", platformTitle: "On your desktop, on your phone, or on your own server",
    faqKicker: "FAQ", faqTitle: "Frequently asked questions",
    faq: [
      ["Do terminals survive closing the app?", "Persistent terminals do. Desktop local terminals, plus SSH hosts and managed devices with persistent terminals enabled, keep running in the background; take them over from Background sessions.\nTemporary terminals end on disconnect: Telnet is always temporary, and so is a tab opened while the persistent terminal component is not ready (the tab says so). WinRM terminals end when closed."],
      ["Will the AI change my servers on its own?", "Not by default. Before running a command or writing a file it shows the command or diff and waits. Only grants you give per host and path, or a higher permission mode you choose, skip that prompt."],
      ["Can content be masked before it reaches the model?", "Yes, once you turn it on: download the local model in Settings → AI data masking (about 147 MB) and enable it. Detection can miss things, and images are not masked."],
      ["Is sync end-to-end encrypted?", "Not by default. Data is encrypted on the client and the server stores only ciphertext, but your password reaches the server at sign-in, so its operator could decrypt. Use only a server you trust, over HTTPS.\nWith version 2.1, an account can turn on end-to-end encryption in the app. Version 2.1 is at present available as a release candidate (RC update channel), but not yet for iPhone and iPad; the stable 2.0 does not have it. This is a preview without a review by outside cryptography experts, so try it with a test account first. The server can then no longer read the synced data, the browser can only manage the account, and if you lose the account key and all your devices, the data cannot be recovered."],
      ["Do I have to run a server?", "No. The desktop app works on its own. You need the self-hosted server for sync across devices, managed devices, share and replay links, and browser access."],
      ["Does it run on phones and tablets?", "The iOS / iPadOS app is on the App Store; Android (arm64, Android 8.0 or later) installs from an APK. The mobile apps have no local terminals; they connect to SSH hosts and managed devices, with persistent terminals as on the desktop. Long-press in a terminal to select text, then copy, paste or ask AI; the other actions are in the ⋯ menu of the terminal toolbar."],
      ["App Store or TestFlight?", "Use the App Store version day to day. Join TestFlight if you want new features early and are willing to report problems."],
      ["How do I use NexTerm from Claude Code?", "Turn on Settings → MCP server, create a token, and copy the command or configuration from the card into your client. A token's scope is Read-only, Operate (always ask), or Full (follow AI permissions)."],
      ["After upgrading to 2.0, the server can't reach Ollama on localhost?", "Multi-user servers now refuse connections to the server host by default. Have a super administrator turn on \"Allow connections to the server host\". Desktop and mobile apps are unaffected."],
    ] as Item[],
    footer: {
      product: "Product", docs: "Docs", project: "Project",
      download: "Download", releases: "Releases", issues: "Issues",
      featuresDoc: "Features", securityDoc: "Security", agentDoc: "Device agent", serverDoc: "Server deployment",
      privacy: "Privacy Policy", license: "MIT License",
      languages: "Interface languages: English, 简体中文, 繁體中文, 日本語, 한국어, Deutsch, Français, Español, Русский",
    },
  },
};

// docs links the Chinese page to the Chinese documents and the English page to their English versions where they exist.
const docs = {
  zh: { features: `${blob}/docs/features.md`, security: `${blob}/docs/security.md`, agent: `${blob}/docs/device-agent.md`, server: `${blob}/deploy/systemd/README.md` },
  en: { features: `${blob}/docs/features.en.md`, security: `${blob}/docs/security.en.md`, agent: `${blob}/docs/device-agent.en.md`, server: `${blob}/deploy/systemd/README.md` },
};

function GithubIcon({ size = 19 }: { size?: number }) {
  return <svg width={size} height={size} viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><path d="M12 .5C5.65.5.5 5.65.5 12c0 5.08 3.29 9.39 7.86 10.91.58.11.79-.25.79-.55 0-.27-.01-1.17-.02-2.12-3.2.7-3.88-1.36-3.88-1.36-.52-1.33-1.28-1.68-1.28-1.68-1.04-.71.08-.7.08-.7 1.15.08 1.76 1.18 1.76 1.18 1.03 1.76 2.7 1.25 3.35.96.1-.75.4-1.25.72-1.54-2.55-.29-5.24-1.28-5.24-5.69 0-1.26.45-2.28 1.19-3.09-.12-.29-.52-1.46.11-3.05 0 0 .97-.31 3.17 1.18a11 11 0 0 1 5.77 0c2.2-1.49 3.17-1.18 3.17-1.18.63 1.59.23 2.76.11 3.05.74.81 1.19 1.83 1.19 3.09 0 4.42-2.7 5.4-5.27 5.68.41.36.78 1.06.78 2.14 0 1.55-.01 2.79-.01 3.17 0 .31.21.67.8.55A11.51 11.51 0 0 0 23.5 12C23.5 5.65 18.35.5 12 .5Z" /></svg>;
}

function SectionHeading({ kicker, title, text, centered = false }: { kicker: string; title: string; text?: string; centered?: boolean }) {
  return <div className={`section-heading${centered ? " is-centered" : ""}`}>
    <span className="kicker">{kicker}</span>
    <h2>{title}</h2>
    {text && <p>{text}</p>}
  </div>;
}

function Points({ items, icons, children }: { items: Item[]; icons: LucideIcon[]; children?: (index: number) => ReactNode }) {
  return <div className="point-grid">
    {items.map(([title, text], index) => {
      const Icon = icons[index];
      return <article className="point" key={title}>{Icon && <Icon size={18} aria-hidden="true" />}<div><h3>{title}</h3><p>{text}</p>{children?.(index)}</div></article>;
    })}
  </div>;
}

function initialLanguage(): Language {
  return document.documentElement.lang === "en" ? "en" : "zh";
}

function App() {
  const [language, setLanguage] = useState<Language>(initialLanguage);
  const [theme, setTheme] = useState<Theme>(document.documentElement.dataset.theme === "light" ? "light" : "dark");
  const [view, setView] = useState<DemoMode>("terminal");
  const t = copy[language];
  const links = docs[language];

  // The English page lives at /en/ so crawlers and link previews get English metadata; keep the address and the
  // document metadata in step with the language shown.
  useEffect(() => {
    document.documentElement.lang = language === "zh" ? "zh-CN" : "en";
    document.title = t.meta.title;
    document.querySelector('meta[name="description"]')?.setAttribute("content", t.meta.description);
    const path = language === "en" ? "/en/" : "/";
    if (window.location.pathname !== path && (window.location.pathname === "/" || window.location.pathname.startsWith("/en"))) {
      window.history.replaceState(null, "", `${path}${window.location.search}${window.location.hash}`);
    }
  }, [language, t]);

  // showDemo switches the hero demo and brings it into view, with the selected tab focused.
  const showDemo = (mode: DemoMode) => {
    setView(mode);
    const reduced = window.matchMedia?.("(prefers-reduced-motion: reduce)").matches === true;
    document.getElementById("demo")?.scrollIntoView({ behavior: reduced ? "auto" : "smooth", block: "start" });
    window.requestAnimationFrame(() => document.getElementById(`demo-tab-${mode}`)?.focus({ preventScroll: true }));
  };

  const toggleTheme = () => {
    const next = theme === "dark" ? "light" : "dark";
    document.documentElement.dataset.theme = next;
    localStorage.setItem("nexterm.site.theme", next);
    setTheme(next);
  };
  const toggleLanguage = () => {
    const next = language === "zh" ? "en" : "zh";
    localStorage.setItem("nexterm.site.language", next);
    setLanguage(next);
  };

  const demoButton = (mode: DemoMode, className = "button button-secondary") =>
    <button type="button" className={className} onClick={() => showDemo(mode)}><Play size={15} aria-hidden="true" />{t.seeDemo}</button>;

  return <>
    <header className="site-header">
      <div className="container header-inner">
        <a className="brand" href="#top" aria-label={t.home}><img src="/brand/nexterm-mark-128.png" alt="" /><span>NexTerm</span></a>
        <nav className="nav-links" aria-label={t.navLabel}>
          {(Object.keys(t.nav) as (keyof typeof t.nav)[]).map((id) => <a key={id} href={`#${id}`}>{t.nav[id]}</a>)}
        </nav>
        <div className="header-actions">
          <a className="button button-primary header-download" href="#download"><Download size={15} aria-hidden="true" />{t.nav.download}</a>
          <a className="icon-link" href={repository} target="_blank" rel="noreferrer" aria-label="GitHub"><GithubIcon size={19} /></a>
          <button className="icon-link language-button" type="button" onClick={toggleLanguage} aria-label={t.languageLabel} lang={language === "zh" ? "en" : "zh-CN"}>{t.language}</button>
          <button className="icon-link" type="button" onClick={toggleTheme} aria-label={theme === "dark" ? t.themeDark : t.themeLight}>{theme === "dark" ? <Sun size={18} /> : <Moon size={18} />}</button>
        </div>
      </div>
    </header>

    <main id="top">
      <section className="hero">
        <div className="hero-grid" aria-hidden="true" />
        <div className="container hero-inner">
          <span className="eyebrow">{t.eyebrow}</span>
          <h1>{t.heroLead}<br /><span className="accent-text">{t.heroAccent}</span></h1>
          <p className="hero-copy">{t.intro}</p>
          <div className="hero-actions">
            <a className="button button-primary" href="#download"><Download size={17} aria-hidden="true" />{t.download}</a>
            <a className="button button-secondary" href={repository} target="_blank" rel="noreferrer"><GithubIcon size={17} />{t.source}</a>
          </div>
          <p className="hero-platforms">{t.platforms}</p>
          <FeatureDemos language={language} mode={view} onChange={setView} />
        </div>
      </section>

      <div className="connection-strip">
        <ul className="container" aria-label={t.connectionsLabel}>
          {t.connections.map((name) => <li key={name}>{name}</li>)}
        </ul>
      </div>

      <section className="section" id="features">
        <div className="container">
          <SectionHeading kicker={t.featuresKicker} title={t.featuresTitle} />
          <div className="tool-grid">
            {features.map(({ id, icon: Icon, demo, size }) => {
              const [title, text] = t.features[id];
              return <article className={`tool-card is-${size}`} key={id}>
                <span className="tool-icon"><Icon size={18} aria-hidden="true" /></span>
                <h3>{title}</h3>
                <p>{text}</p>
                {demo && demoButton(demo, "tool-demo")}
              </article>;
            })}
          </div>
        </div>
      </section>

      <section className="section section-muted" id="ai">
        <div className="container split">
          <div>
            <SectionHeading kicker={t.aiKicker} title={t.aiTitle} text={t.aiText} />
            {demoButton("ai")}
          </div>
          <Points items={t.aiPoints} icons={aiIcons}>
            {(index) => index === 3 && <div className="point-command"><p>{t.mcpCaption}</p><CopyCommand command={mcpCommand} language={language} /></div>}
          </Points>
        </div>
      </section>

      <section className="section" id="kubernetes">
        <div className="container split">
          <div>
            <SectionHeading kicker={t.kubeKicker} title={t.kubeTitle} text={t.kubeText} />
            {demoButton("kube")}
          </div>
          <div>
            <Points items={t.kubePoints} icons={kubeIcons} />
            <p className="fine-print">{t.kubeNote}</p>
          </div>
        </div>
      </section>

      <section className="section section-muted" id="security">
        <div className="container">
          <SectionHeading kicker={t.securityKicker} title={t.securityTitle} centered />
          <div className="security-grid">
            {t.security.map(([title, text], index) => {
              const Icon = securityIcons[index];
              return <article className="security-card" key={title}>{Icon && <Icon size={18} aria-hidden="true" />}<h3>{title}</h3><p>{text}</p></article>;
            })}
          </div>
          <p className="section-more"><a href={links.security} target="_blank" rel="noreferrer">{t.securityMore} →</a></p>
        </div>
      </section>

      <section className="section" id="download">
        <div className="container">
          <SectionHeading kicker={t.platformKicker} title={t.platformTitle} centered />
          <DownloadPicker language={language} />
        </div>
      </section>

      <section className="section section-muted" id="faq">
        <div className="container">
          <SectionHeading kicker={t.faqKicker} title={t.faqTitle} />
          <div className="faq-list">
            {t.faq.map(([question, answer]) => <details className="faq-item" key={question}>
              <summary>{question}</summary>
              {answer.split("\n").map((paragraph) => <p key={paragraph}>{paragraph}</p>)}
            </details>)}
          </div>
        </div>
      </section>
    </main>

    <footer className="site-footer">
      <div className="container footer-inner">
        <div className="footer-brand">
          <a className="brand" href="#top"><img src="/brand/nexterm-mark-128.png" alt="" /><span>NexTerm</span></a>
          <p>{t.footer.languages}</p>
          <span className="copyright">© 2026 Hello-CTF</span>
        </div>
        <nav className="footer-columns" aria-label={t.footer.docs}>
          <div>
            <h2>{t.footer.product}</h2>
            <a href="#download">{t.footer.download}</a>
            <a href={`${repository}/releases`} target="_blank" rel="noreferrer">{t.footer.releases}</a>
            <a href={`${repository}/issues`} target="_blank" rel="noreferrer">{t.footer.issues}</a>
          </div>
          <div>
            <h2>{t.footer.docs}</h2>
            <a href={links.features} target="_blank" rel="noreferrer">{t.footer.featuresDoc}</a>
            <a href={links.security} target="_blank" rel="noreferrer">{t.footer.securityDoc}</a>
            <a href={links.agent} target="_blank" rel="noreferrer">{t.footer.agentDoc}</a>
            <a href={links.server} target="_blank" rel="noreferrer">{t.footer.serverDoc}</a>
          </div>
          <div>
            <h2>{t.footer.project}</h2>
            <a href={repository} target="_blank" rel="noreferrer">GitHub</a>
            <a href={language === "en" ? "/privacy.html#en" : "/privacy.html#zh"}>{t.footer.privacy}</a>
            <a href={`${blob}/LICENSE`} target="_blank" rel="noreferrer">{t.footer.license}</a>
          </div>
        </nav>
      </div>
    </footer>
  </>;
}

export default App;
