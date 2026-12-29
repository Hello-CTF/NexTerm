import { useEffect, useRef, useState, type KeyboardEvent } from "react";
import { Apple, Check, Copy, Download, ExternalLink, Laptop, Monitor, Server, Smartphone, type LucideIcon } from "lucide-react";

const repository = "https://github.com/Hello-CTF/NexTerm";
const latestRelease = `${repository}/releases/latest`;
const releasesPage = `${repository}/releases`;
const installCommand = "curl -fsSL https://nexterm.work/install.sh | sudo bash";
const appStoreLink = "https://apps.apple.com/app/id6824263774";
const testFlightLink = "https://testflight.apple.com/join/ds62pzPz";
const quarantineCommand = "xattr -dr com.apple.quarantine /Applications/NexTerm.app";
const serverGuide = { zh: `${repository}#部署服务端`, en: `${repository}/blob/master/README_EN.md#deploy-the-server` };

type Language = "zh" | "en";
export type Arch = "amd64" | "arm64";
export type PlatformId = "windows" | "macos" | "linux" | "server" | "android" | "ios";

interface Platform {
  id: PlatformId;
  icon: LucideIcon;
  archs: Arch[];
  // asset returns the release file name for this platform, or null when it ships elsewhere.
  asset: ((arch: Arch, version: string) => string) | null;
}

const platforms: Platform[] = [
  { id: "windows", icon: Monitor, archs: ["amd64", "arm64"], asset: (arch, version) => `nexterm-desktop_windows_${arch}_${version}.exe` },
  { id: "macos", icon: Apple, archs: ["arm64", "amd64"], asset: (arch, version) => `nexterm-desktop_macos_${arch}_${version}.dmg` },
  { id: "linux", icon: Laptop, archs: ["amd64", "arm64"], asset: (arch, version) => `nexterm-desktop_linux_${arch}_${version}.deb` },
  { id: "server", icon: Server, archs: ["amd64", "arm64"], asset: (arch, version) => `nexterm-server_linux_${arch}_${version}.tar.gz` },
  { id: "android", icon: Smartphone, archs: ["arm64"], asset: (_arch, version) => `nexterm-desktop_android_arm64_${version}.apk` },
  { id: "ios", icon: Smartphone, archs: [], asset: null },
];

const text = {
  zh: {
    names: { windows: "Windows", macos: "macOS", linux: "Linux 桌面", server: "Linux 服务端", android: "Android", ios: "iOS / iPadOS" },
    archNames: { amd64: "x64", arm64: "ARM64" }, macArchNames: { amd64: "Intel", arm64: "Apple Silicon" },
    detected: "当前设备", choose: "选择系统",
    download: "下载", appStore: "在 App Store 下载", testflight: "加入 TestFlight 抢先体验", version: "最新版本", loading: "正在获取最新版本…",
    releases: "全部版本与更新记录", unavailable: "无法获取最新版本，请前往 Releases 下载。",
    copy: "复制", copied: "已复制", serverGuide: "访问、升级与配置说明",
    notes: {
      windows: "运行安装器即可。未做代码签名，若提示未知发布者，选「更多信息 → 仍要运行」。",
      macos: "拖入「应用程序」；Intel 机型请切换上方架构。若提示无法验证，在「隐私与安全性」选「仍要打开」；提示已损坏则执行：",
      linux: "需 GTK 4.14+ 与 WebKitGTK 6.0，下载后执行：",
      server: "需带 systemd 的 Linux（amd64 / arm64，不支持 musl / Alpine），以 root 执行。默认监听 127.0.0.1:8080。",
      android: "支持 Android 8.0+（arm64）手机、平板与折叠屏，下载 APK 安装。不含本机终端与 MCP 服务器。",
      ios: "日常使用推荐 App Store，抢先体验可加入 TestFlight。不含本机终端与 MCP 服务器。",
    },
  },
  en: {
    names: { windows: "Windows", macos: "macOS", linux: "Linux desktop", server: "Linux server", android: "Android", ios: "iOS / iPadOS" },
    archNames: { amd64: "x64", arm64: "ARM64" }, macArchNames: { amd64: "Intel", arm64: "Apple Silicon" },
    detected: "Detected", choose: "Choose a system",
    download: "Download", appStore: "Download on the App Store", testflight: "Join TestFlight for early builds", version: "Latest version", loading: "Fetching the latest version…",
    releases: "All releases and changelogs", unavailable: "The latest version could not be loaded; download it from Releases.",
    copy: "Copy", copied: "Copied", serverGuide: "Access, upgrade, and configuration guide",
    notes: {
      windows: "Run the installer. Unsigned build: if warned, choose More info → Run anyway.",
      macos: "Drag to Applications (pick Intel above on Intel Macs). If blocked, allow in Privacy & Security; if reported damaged, run:",
      linux: "Requires GTK 4.14+ and WebKitGTK 6.0. Install with:",
      server: "Run as root on systemd Linux (amd64 / arm64; musl/Alpine unsupported). Listens on 127.0.0.1:8080 by default.",
      android: "Android 8.0+ (arm64) phones, tablets, and foldables. No local terminal or MCP server on mobile.",
      ios: "Use App Store daily, or TestFlight for early builds. No local terminal or MCP server on mobile.",
    },
  },
};

export interface Detection { platform: PlatformId; arch: Arch }

// detectDevice reads the platform synchronously from the user agent. Macs default to Apple Silicon
// and Android to arm64; every other platform defaults to amd64.
export function detectDevice(): Detection {
  const ua = typeof navigator !== "undefined" ? navigator.userAgent : "";
  const touchPoints = typeof navigator !== "undefined" ? navigator.maxTouchPoints : 0;
  let platform: PlatformId = "windows";
  if (/Android/i.test(ua)) platform = "android";
  else if (/iPhone|iPad|iPod/i.test(ua) || (/Macintosh/.test(ua) && touchPoints > 1)) platform = "ios";
  else if (/Windows/i.test(ua)) platform = "windows";
  else if (/Macintosh|Mac OS X/i.test(ua)) platform = "macos";
  else if (/Linux|X11|CrOS/i.test(ua)) platform = "linux";
  return { platform, arch: platform === "macos" || platform === "android" ? "arm64" : "amd64" };
}

interface Release { version: string; assets: Map<string, string> }

interface ReleaseEntry {
  tag_name: string;
  draft?: boolean;
  prerelease?: boolean;
  assets: { name: string; browser_download_url: string }[];
}

function toRelease(entry: ReleaseEntry): Release {
  return { version: entry.tag_name.replace(/^v/, ""), assets: new Map(entry.assets.map((asset) => [asset.name, asset.browser_download_url])) };
}

// fetchLatestRelease reads the release index the Pages workflow publishes next to the site, newest first, and
// falls back to the GitHub API, whose anonymous rate limit visitors share per address.
async function fetchLatestRelease(): Promise<Release> {
  try {
    const response = await fetch("/releases.json", { cache: "no-cache" });
    if (!response.ok) throw new Error(`release index ${response.status}`);
    const entries = await response.json() as unknown;
    if (!Array.isArray(entries)) throw new Error("release index is not a list");
    const stable = (entries as ReleaseEntry[]).find((entry) => !entry.draft && !entry.prerelease && typeof entry.tag_name === "string" && Array.isArray(entry.assets));
    if (!stable) throw new Error("release index has no stable release");
    return toRelease(stable);
  } catch {
    const response = await fetch("https://api.github.com/repos/Hello-CTF/NexTerm/releases/latest", { headers: { Accept: "application/vnd.github+json" } });
    if (!response.ok) throw new Error(`GitHub API ${response.status}`);
    return toRelease(await response.json() as ReleaseEntry);
  }
}

export function CopyCommand({ command, language }: { command: string; language: Language }) {
  const [copied, setCopied] = useState(false);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(command);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1800);
    } catch {
      setCopied(false);
    }
  };
  return (
    <div className="command">
      <code>{command}</code>
      <button type="button" className="command-copy" onClick={() => void copy()} aria-label={text[language].copy}>
        {copied ? <Check size={15} /> : <Copy size={15} />}
        <span>{copied ? text[language].copied : text[language].copy}</span>
      </button>
    </div>
  );
}

export function DownloadPicker({ language }: { language: Language }) {
  const t = text[language];
  const [detected] = useState<Detection>(() => detectDevice());
  const [selected, setSelected] = useState<PlatformId>(() => detected.platform);
  const [arch, setArch] = useState<Arch>(() => detected.arch);
  const [release, setRelease] = useState<Release | null>(null);
  const [releaseError, setReleaseError] = useState(false);
  const mounted = useRef(false);
  const tabsRef = useRef<HTMLDivElement>(null);
  const tabRefs = useRef<Partial<Record<PlatformId, HTMLButtonElement | null>>>({});

  useEffect(() => {
    let active = true;
    fetchLatestRelease().then((latest) => active && setRelease(latest)).catch(() => active && setReleaseError(true));
    return () => { active = false; };
  }, []);

  useEffect(() => {
    const tab = tabRefs.current[selected];
    if (!tab) return;
    if (!mounted.current) {
      mounted.current = true;
      const list = tabsRef.current;
      if (list && list.scrollWidth > list.clientWidth) {
        list.scrollLeft = Math.max(0, tab.offsetLeft - (list.clientWidth - tab.clientWidth) / 2);
      }
      return;
    }
    tab.scrollIntoView({ inline: "center", block: "nearest" });
  }, [selected]);

  const platform = platforms.find((item) => item.id === selected) ?? platforms[0];
  const effectiveArch = platform.archs.includes(arch) ? arch : platform.archs[0];
  const assetName = platform.asset && effectiveArch && release ? platform.asset(effectiveArch, release.version) : null;
  const assetUrl = assetName ? release?.assets.get(assetName) : undefined;
  const PlatformIcon = platform.icon;
  const archNames = platform.id === "macos" ? t.macArchNames : t.archNames;

  // onTabKeyDown moves between platforms with the arrow, Home and End keys, as in the demo tabs.
  const onTabKeyDown = (event: KeyboardEvent<HTMLButtonElement>) => {
    const ids = platforms.map((item) => item.id);
    const index = ids.indexOf(selected);
    const next =
      event.key === "ArrowRight" ? ids[(index + 1) % ids.length]
      : event.key === "ArrowLeft" ? ids[(index - 1 + ids.length) % ids.length]
      : event.key === "Home" ? ids[0]
      : event.key === "End" ? ids[ids.length - 1]
      : null;
    if (!next) return;
    event.preventDefault();
    setSelected(next);
    tabRefs.current[next]?.focus();
  };

  return (
    <div className="download-picker">
      <div className="download-tabs" role="tablist" aria-label={t.choose} ref={tabsRef}>
        {platforms.map((item) => {
          const Icon = item.icon;
          const active = item.id === selected;
          return (
            <button key={item.id} type="button" role="tab" id={`download-tab-${item.id}`} aria-controls="download-panel"
              aria-selected={active} tabIndex={active ? 0 : -1} ref={(element) => { tabRefs.current[item.id] = element; }}
              className={`download-tab ${active ? "is-active" : ""}`} onClick={() => setSelected(item.id)} onKeyDown={onTabKeyDown}>
              <Icon size={16} />
              <span>{t.names[item.id]}</span>
              {detected.platform === item.id && <span className="download-detected" role="img" aria-label={t.detected} title={t.detected} />}
            </button>
          );
        })}
      </div>

      <div className="download-panel" id="download-panel" role="tabpanel" aria-labelledby={`download-tab-${platform.id}`}>
        <div className="download-head">
          <PlatformIcon size={22} />
          <div>
            <div className="download-head-title">
              <strong>{t.names[platform.id]}</strong>
              {detected.platform === platform.id && <span className="download-detected-badge">{t.detected}</span>}
            </div>
            {platform.asset && <span className="download-version">
              {release ? `${t.version} v${release.version}` : releaseError ? t.unavailable : t.loading}
            </span>}
          </div>
        </div>

        {platform.archs.length > 1 && (
          <div className="download-archs" role="group">
            {platform.archs.map((value) => (
              <button key={value} type="button" className={`download-arch ${value === effectiveArch ? "is-active" : ""}`}
                aria-pressed={value === effectiveArch} onClick={() => setArch(value)}>
                {archNames[value]}
              </button>
            ))}
          </div>
        )}

        {platform.id === "server" && <CopyCommand command={installCommand} language={language} />}

        {platform.asset && (
          <div className="download-actions">
            <a className={`button ${platform.id === "server" ? "button-secondary" : "button-primary"}`} href={assetUrl ?? latestRelease} target={assetUrl ? undefined : "_blank"} rel="noreferrer">
              <Download size={17} />{t.download} {t.names[platform.id]}{effectiveArch && platform.archs.length > 1 ? ` · ${archNames[effectiveArch]}` : ""}
            </a>
          </div>
        )}
        {platform.id === "ios" && (
          <div className="download-actions">
            <a className="button button-primary" href={appStoreLink} target="_blank" rel="noreferrer">
              <Apple size={17} />{t.appStore}
            </a>
            <a className="button button-secondary" href={testFlightLink} target="_blank" rel="noreferrer">
              {t.testflight}
            </a>
          </div>
        )}
        {assetName && <p className="download-file">{assetName}</p>}

        <p className="download-note">{t.notes[platform.id]}</p>
        {platform.id === "server" && <a className="download-link" href={serverGuide[language]} target="_blank" rel="noreferrer">{t.serverGuide}</a>}
        {platform.id === "macos" && <CopyCommand command={quarantineCommand} language={language} />}
        {platform.id === "linux" && <CopyCommand command={`sudo apt install ./${assetName ?? `nexterm-desktop_linux_${effectiveArch}_<version>.deb`}`} language={language} />}
      </div>
      <a className="download-releases" href={releasesPage} target="_blank" rel="noreferrer"><ExternalLink size={15} />{t.releases}</a>
    </div>
  );
}
