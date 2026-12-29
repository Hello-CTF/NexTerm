import { useEffect, useState, type ReactNode } from "react";
import {
  Bot, Boxes, CalendarClock, Container, Download, EyeOff, KeyRound, ListChecks, Moon, Network, Play, Plug, RefreshCw,
  Server, ShieldCheck, Share2, SquareTerminal, Sun, type LucideIcon,
} from "lucide-react";
import { FeatureDemos, type DemoMode } from "./Demos";
import { CopyCommand, detectDevice, DownloadPicker, type PlatformId } from "./Download";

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
  { id: "tools", icon: ListChecks, demo: "files", size: "small" },
  { id: "ops", icon: Container, demo: "docker", size: "small" },
  { id: "kube", icon: Boxes, demo: "kube", size: "small" },
  { id: "devices", icon: Share2, size: "wide" },
  { id: "selfhost", icon: Server, size: "wide" },
];
const aiIcons: LucideIcon[] = [ListChecks, CalendarClock, EyeOff, Plug];
const securityIcons: LucideIcon[] = [KeyRound, RefreshCw, ShieldCheck, Network];

const copy = {
  zh: {
    meta: {
      title: "NexTerm - 断线不丢的持久终端与 AI 运维工作台",
      description: "NexTerm 是开源（MIT）、原生 Go + Wails（无 Electron）、可自托管的终端与 AI 运维工作台：持久终端断网不丢，AI 助手动手前先确认并支持本地脱敏，文件、Docker、数据库和 Kubernetes 都在一个窗口里。支持 Windows、macOS、Linux、iOS 和 Android。",
    },
    nav: { features: "功能", ai: "AI", security: "安全", download: "下载", faq: "FAQ" }, navLabel: "页面导航",
    home: "NexTerm 首页", themeDark: "切换到浅色主题", themeLight: "切换到深色主题", language: "EN", languageLabel: "Switch to English",
    eyebrow: "开源 MIT · 原生 Go + Wails（无 Electron）· 可自托管",
    heroLead: "断线不丢的持久终端，", heroAccent: "带上 AI 的全能运维台",
    intro: "合盖、断网或切到手机都不中断会话；内置动手前先确认、支持本地脱敏的 AI 助手，把 SSH、文件、Docker、Kubernetes 与数据库收进一个原生应用。",
    downloadFor: {
      windows: "下载 Windows 版",
      macos: "下载 macOS 版",
      linux: "下载 Linux 版",
      server: "下载 Linux 服务端",
      android: "下载 Android 版",
      ios: "获取 iOS / iPadOS 版",
    } as Record<PlatformId, string>,
    source: "GitHub",
    platforms: "Windows · macOS · Linux · iOS / iPadOS · Android · 自托管服务端",
    connectionsLabel: "支持的连接",
    connections: ["SSH", "WinRM", "Telnet", "本机终端", "Docker", "Kubernetes", "受管设备", "RDP", "VNC"],
    featuresKicker: "功能", featuresTitle: "常用的运维工具，都在这里",
    features: {
      persistent: ["持久终端", "合盖、退出或断网均不中断，随时在「后台会话」接管并补齐离线输出，跨设备续接。"],
      ai: ["AI 助手", "结合终端、文件、容器与集群上下文排查，写操作先展示命令或 diff，确认后执行。"],
      tools: ["远程文件与回放", "在线编辑与传输远程文件，支持命令块、历史搜索、时间轴回放、分屏与广播。"],
      ops: ["Docker 与数据库", "按 Compose 分组管理容器与合并日志，内置 MySQL、PostgreSQL、Redis 与端口转发。"],
      kube: ["Kubernetes", "多集群总览、YAML、日志与 exec，RBAC 感知禁权保护，支持 Helm 查看与卸载。"],
      devices: ["受管设备与分享", "一行命令接入 Linux、macOS 或 Windows 设备，支持告警与默认只读的限时终端分享。"],
      selfhost: ["自托管服务端", "一条命令部署多用户服务端：TOTP、审计日志与跨设备加密同步，支持 SQLite、PG 与 MySQL。"],
    } as Record<FeatureId, Item>,
    seeDemo: "看演示",
    aiKicker: "AI 助手", aiTitle: "先问你，再动手", aiText: "AI 助手在当前主机上实际排查，而不是只贴一段建议。每一步执行了什么，都看得到。",
    aiPoints: [
      ["确认与限时授权", "写操作先展示命令或 diff；信任的主机和路径可限时授权，免去逐条确认。"],
      ["计划、定时与记忆", "计划模式先出方案再动手，定时任务自动巡检，长期记忆保留你的环境约定。"],
      ["本地信息脱敏", "可选本地模型（约 147 MB，默认关闭）在发往 AI 前替换敏感信息；图片不脱敏。"],
      ["模型自选与 MCP", "支持 OpenAI 兼容接口、Claude 与 Ollama；开启 MCP 服务器（默认关闭）即可用限时令牌接入 Claude Code，仍遵循确认规则。"],
    ] as Item[],
    mcpCaption: "在「设置 → MCP 服务器」创建令牌后，Claude Code 一条命令即可接入：",
    securityKicker: "安全", securityTitle: "透明的安全模型",
    security: [
      ["凭据保护", "桌面和移动端用保护密码或系统级保护（DPAPI / Keychain）加密保存，移动端支持生物识别。保护密码忘了无法恢复。"],
      ["跨设备加密同步", "跨设备加密同步（可选端到端加密预览）：默认服务端仅存密文，请配合 HTTPS 使用你信任的服务端；也可在 App 内开启端到端加密（预览），开启后服务端无法读取同步数据。"],
      ["更新校验", "桌面版安装更新前验证 Minisign 签名。Windows 安装包没有 Authenticode 代码签名，首次运行会提示未知发布者。"],
      ["服务端出站", "多用户服务端替账号发起的连接会逐个检查地址：云元数据地址始终拒绝，服务器本机默认拒绝，由管理员放行。"],
    ] as Item[],
    securityMore: "完整的安全说明", e2eeMore: "端到端加密账号",
    platformKicker: "下载", platformTitle: "装在电脑上，带在手机里，或部署到自己的服务器",
    faqKicker: "FAQ", faqTitle: "常见问题",
    faq: [
      ["关掉 App，终端还在吗？", "持久终端还在。桌面的本机终端，以及开启了持久终端的 SSH 主机和受管设备，都会在后台继续运行，回来在「后台会话」接管即可。\n临时终端断开就结束：Telnet 始终是临时终端；持久终端组件没就绪时新开的也是，标签上会注明。WinRM 终端随关闭结束。"],
      ["一定要自托管服务端吗？", "不用，桌面和移动 App 单独就能用。多设备加密同步、受管设备、分享与回放链接、浏览器访问，才需要自托管服务端。"],
      ["AI 会未经允许执行命令吗？数据隐私怎么保障？", "默认不会自动执行：写操作前先展示命令或 diff，等你允许；只有你显式授予的限时权限或调高的权限模式才跳过确认。\n如需脱敏，可在「设置 → AI 信息脱敏」下载本地模型（约 147 MB，默认关闭），在内容发给 AI 前替换敏感信息；图片不脱敏。"],
      ["同步是端到端加密吗？", "支持跨设备加密同步（可选端到端加密预览）。默认服务端只存密文，但运营者理论上可解密，请仅在 HTTPS 下使用你信任的服务端。\n可在 App 内为账号开启端到端加密（预览），开启后服务端无法读取同步数据；代价是浏览器只能管理账号，且账号密钥与全部设备丢失时数据无法恢复。"],
      ["iPhone、iPad 和 Android 上能用吗？", "可以。iPhone 与 iPad 版上架 App Store；Android（arm64，Android 8.0+）下载 APK 安装，平板与折叠屏支持分屏。\n移动端不含本机终端与 MCP 服务器，可连接 SSH 主机与受管设备，同样支持持久终端。"],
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
      title: "NexTerm - Persistent terminals & AI ops workbench",
      description: "NexTerm is an open source (MIT), native Go + Wails (no Electron), self-hostable terminal and AI ops workbench: persistent terminals that never drop, approval-gated AI with optional local masking, and files, Docker, databases, and Kubernetes in one app.",
    },
    nav: { features: "Features", ai: "AI", security: "Security", download: "Download", faq: "FAQ" }, navLabel: "Page navigation",
    home: "NexTerm home", themeDark: "Switch to light theme", themeLight: "Switch to dark theme", language: "中", languageLabel: "切换到中文",
    eyebrow: "Open source (MIT) · Native Go + Wails (no Electron) · Self-hostable",
    heroLead: "Persistent terminals that never drop.", heroAccent: "One AI ops workbench for every device.",
    intro: "Survive lid closes, drops, and phone handoffs—with an approval-gated AI copilot, optional local masking, and SSH, files, Docker, Kubernetes, and databases in one native app.",
    downloadFor: {
      windows: "Download for Windows",
      macos: "Download for macOS",
      linux: "Download for Linux",
      server: "Download Linux server",
      android: "Download for Android",
      ios: "Get for iOS & iPadOS",
    } as Record<PlatformId, string>,
    source: "GitHub",
    platforms: "Windows · macOS · Linux · iOS / iPadOS · Android · self-hosted server",
    connectionsLabel: "Supported connections",
    connections: ["SSH", "WinRM", "Telnet", "Local shell", "Docker", "Kubernetes", "Managed devices", "RDP", "VNC"],
    featuresKicker: "Features", featuresTitle: "The tools you reach for, in one place",
    features: {
      persistent: ["Persistent terminals", "Keep running through closed tabs, quits, and drops. Take over from Background sessions with missed output on any device."],
      ai: ["AI assistant", "Investigates using terminal, file, container, and cluster context. Shows commands or diffs and waits for approval before acting."],
      tools: ["Files & timeline replay", "Edit and transfer remote files in place, with command blocks, history search, timeline replay, splits, and broadcast."],
      ops: ["Docker & databases", "Group containers by Compose stack with merged logs, plus MySQL, PostgreSQL, Redis, and port forwards in one tab."],
      kube: ["Kubernetes", "Multi-cluster overview, Pod logs, and exec with RBAC-aware guards, production confirmations, and Helm inspect and uninstall."],
      devices: ["Devices & sharing", "Enroll Linux, macOS, or Windows devices with resource and downtime alerts, plus revocable read-only terminal sharing."],
      selfhost: ["Self-hosted server", "One-command self-hosting with multi-user accounts, TOTP, audit logs, and encrypted sync on SQLite, PostgreSQL, MySQL, or MariaDB."],
    } as Record<FeatureId, Item>,
    seeDemo: "See the demo",
    aiKicker: "AI assistant", aiTitle: "It asks first, then acts", aiText: "The assistant investigates on the host itself instead of pasting advice, and every step it takes is visible.",
    aiPoints: [
      ["Approval & scoped grants", "Writes show commands or diffs first. Grant trusted hosts and paths for a set window to skip repeated prompts."],
      ["Plans, schedules & memory", "Plan mode proposes before acting, scheduled tasks run routine checks, and long-term memory keeps your conventions."],
      ["Local on-device masking", "Optional local model (~147 MB, off by default) masks sensitive text before it reaches the AI service; images are not masked."],
      ["BYO model & MCP", "Use any OpenAI-compatible API, Claude, or Ollama. Enable the MCP server (off by default) to connect Claude Code with scoped tokens and approvals."],
    ] as Item[],
    mcpCaption: "Create a token in Settings → MCP server, then add NexTerm to Claude Code with one command:",
    securityKicker: "Security", securityTitle: "Transparent by design",
    security: [
      ["Credentials", "Desktop and mobile store credentials under a protection password or OS protection (DPAPI / Keychain), with biometrics on mobile. A forgotten protection password cannot be recovered."],
      ["Encrypted sync", "Encrypted sync across devices (opt-in E2EE preview): servers store ciphertext only—use a trusted server over HTTPS, or opt into E2EE (Preview) in the app so the server cannot read synced data."],
      ["Updates", "Desktop updates are verified against a Minisign signature before install. The Windows installer has no Authenticode signature, so the first run shows an unknown-publisher prompt."],
      ["Server egress", "A multi-user server checks every address it connects to for an account: cloud metadata addresses are always refused, and the server host itself is refused until an administrator allows it."],
    ] as Item[],
    securityMore: "Full security notes", e2eeMore: "End-to-end encrypted accounts",
    platformKicker: "Download", platformTitle: "On your desktop, on your phone, or on your own server",
    faqKicker: "FAQ", faqTitle: "Frequently asked questions",
    faq: [
      ["Do terminals survive closing the app?", "Persistent terminals do. Desktop local terminals, plus SSH hosts and managed devices with persistent terminals enabled, keep running in the background; take them over from Background sessions.\nTemporary terminals end on disconnect: Telnet is always temporary, and so is a tab opened while the persistent terminal component is not ready (the tab says so). WinRM terminals end when closed."],
      ["Do I have to self-host a server?", "No. The desktop and mobile apps work standalone. You only need the self-hosted server for encrypted sync across devices, managed devices, share and replay links, and browser access."],
      ["Will AI run commands without asking, and what about privacy?", "Not by default. Before running a command or writing a file it shows the command or diff and waits; only scoped grants or a higher mode you choose skip prompts.\nFor privacy, enable Settings → AI data masking (optional ~147 MB local model, off by default) to replace sensitive text before sending; images are not masked."],
      ["Is sync end-to-end encrypted?", "NexTerm offers encrypted sync across devices with an opt-in E2EE preview. By default, servers store ciphertext only, but the operator can decrypt it, so use a trusted server over HTTPS.\nYou can opt into end-to-end encryption (Preview) per account in the app so the server can no longer read synced data. Browser access is then limited to account management, and losing both the account key and all devices means data cannot be recovered."],
      ["Does it work on iPhone, iPad, and Android?", "Yes. iPhone and iPad apps are on the App Store; Android (arm64, Android 8.0+) installs via APK, with split panes on tablets and foldables.\nMobile apps have no local terminals or MCP server; they connect to SSH hosts and managed devices with persistent terminals just like desktop."],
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
  zh: { features: `${blob}/docs/features.md`, security: `${blob}/docs/security.md`, e2ee: `${blob}/docs/e2ee.md`, agent: `${blob}/docs/device-agent.md`, server: `${blob}/deploy/systemd/README.md` },
  en: { features: `${blob}/docs/features.en.md`, security: `${blob}/docs/security.en.md`, e2ee: `${blob}/docs/e2ee.en.md`, agent: `${blob}/docs/device-agent.en.md`, server: `${blob}/deploy/systemd/README.md` },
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
  const [view, setView] = useState<DemoMode>("background");
  const [device] = useState(() => detectDevice());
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
            <a className="button button-primary" href="#download"><Download size={17} aria-hidden="true" />{t.downloadFor[device.platform]}</a>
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

      <section className="section" id="security">
        <div className="container">
          <SectionHeading kicker={t.securityKicker} title={t.securityTitle} centered />
          <div className="security-grid">
            {t.security.map(([title, text], index) => {
              const Icon = securityIcons[index];
              return <article className="security-card" key={title}>{Icon && <Icon size={18} aria-hidden="true" />}<h3>{title}</h3><p>{text}</p></article>;
            })}
          </div>
          <p className="section-more"><a href={links.security} target="_blank" rel="noreferrer">{t.securityMore} →</a><a href={links.e2ee} target="_blank" rel="noreferrer">{t.e2eeMore} →</a></p>
        </div>
      </section>

      <section className="section section-muted" id="download">
        <div className="container">
          <SectionHeading kicker={t.platformKicker} title={t.platformTitle} centered />
          <DownloadPicker language={language} />
        </div>
      </section>

      <section className="section" id="faq">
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
