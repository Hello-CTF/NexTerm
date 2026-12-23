package logmask

import (
	"regexp"
	"strings"
)

const pathElement = `[^/\\\s"'<>|:;,()\[\]{}]+`

var (
	placeholderPattern = regexp.MustCompile(`<[a-z]+(?:-[a-z]+)?-(?:\d+|other)>|` + regexp.QuoteMeta(Failed))
	timestamp          = regexp.MustCompile(`\b\d{4}-\d\d-\d\d[T ]\d\d:\d\d(?::\d\d(?:\.\d+)?)?(?:Z|[+-]\d\d:?\d\d)?|\b\d\d:\d\d:\d\d(?:\.\d+)?\b`)
	addressBefore      = regexp.MustCompile(`[0-9a-fA-F:][:-]$`)
	addressAfter       = regexp.MustCompile(`^[:-][0-9a-fA-F:]`)
	urlPattern         = regexp.MustCompile(`\b[a-zA-Z][a-zA-Z0-9+.-]{1,15}://[^\s"'<>]*`)
	fingerprint        = regexp.MustCompile(`\b(?:SHA256|SHA1|MD5):[A-Za-z0-9+/:]{16,}=*|\b(?:[0-9a-fA-F]{2}[:-]){5,}[0-9a-fA-F]{2}\b`)
	emailPattern       = regexp.MustCompile(`[\p{L}\p{N}._%+-]+@[\p{L}\p{N}-]+(?:\.[\p{L}\p{N}-]+)+`)
	userAtHost         = regexp.MustCompile(`[\p{L}\p{N}._\\$-]+@(?:\[[0-9a-fA-F:.%\w]+\]|[\p{L}\p{N}\x{E000}-\x{F8FF}._-]+)`)
	ipv6Candidate      = regexp.MustCompile(`\[?[0-9a-fA-F]{0,4}:[0-9a-fA-F:.]*:[0-9a-fA-F:.]*(?:%[\w.-]+)?\]?`)
	ipv4Pattern        = regexp.MustCompile(`\d{1,3}(?:\.\d{1,3}){3}`)
	// versionPrefix is what makes four numbers a version. Any other word may be a protocol: tcp/10.1.2.3 is an address.
	versionPrefix = regexp.MustCompile(`(?i)(?:chrome|chromium|headlesschrome|edge?|edga|edgios|edg|firefox|fxios|crios|safari|applewebkit|webkit|webkitgtk|webview2?|version|opr|opera|vivaldi|yabrowser|samsungbrowser|electron)/$|\b(?:lib[a-z0-9+_-]+|webkit|webkitgtk|webview2?|version)[ =:]$`)

	// secretToken matches credentials that say what they are by their form.
	secretToken = regexp.MustCompile(`\beyJ[\w-]{8,}\.[\w-]+(?:\.[\w-]*)*|\b(?:gh[a-z]_|github_pat_|glpat-|xox[a-z]-|sk-|npm_|hf_)[\w-]{16,}|\b(?:AKIA|ASIA)[0-9A-Z]{16}\b|\bAIza[\w-]{30,}`)
	// encodedPath is a path or file name with percent-encoded separators or spaces.
	encodedPath = regexp.MustCompile(`[^\s"'<>=]*%(?:2[fF]|5[cC]|20)[^\s"'<>]*`)
	// fixedText is wording that a rule below would take for a path or a host.
	fixedText = regexp.MustCompile(`\binput/output error\b|\bGo struct field [\w.]+|\binstall-device\.sh\b|\bnexterm-agent update --force\b`)

	// stackFrame is a line of a stack dump that names code; the other lines are free text.
	stackFrame = regexp.MustCompile(`^(?:\s*$|\s+\S+:\d+(?: \+0x[0-9a-f]+)?\s*$|\s+at |\S*@\w+://|goroutine \d+ |created by |\.\.\.|[\w./*()\[\]{},·%~-]+\([^ ]*(?:, [^ ]+)*\)\s*$)`)
	plainKey   = strings.NewReplacer("_", "", "-", "")

	// The closing quote is missing where a value was cut off.
	doubleQuoted = regexp.MustCompile(`"[^"\n]*(?:"|$|\n)`)
	// A single quote inside a word is an apostrophe.
	otherQuoted = regexp.MustCompile(`(^|[\s(=:\[])(['‘“「«])([^'’”」»\n]+)(['’”」»])`)

	pathError      = regexp.MustCompile(`(\b(?:open|openat|stat|lstat|list|read|write|readdirent|readlink|mkdir|remove|unlink|unlinkat|rename|copy|upload|download|delete|target|chmod|chtimes|create|exec|fork/exec)\s+)((?:~|[A-Za-z]:)?[/\\][^:\n(]*?)(:\s|\s\(|\n|$)`)
	plainFileError = regexp.MustCompile(`(\b(?:open|openat|stat|lstat|readlink|mkdir|rmdir|remove|unlink|unlinkat|chmod|chdir|chtimes)\s+)([^\s:"'(]+)(:\s)`)
	absolutePath   = regexp.MustCompile(`(^|[\s"'(=:,;\[{>])((?:~|[A-Za-z]:)?(?:[/\\]{1,2}` + pathElement + `)+[/\\]?|~[/\\]?)`)
	relativePath   = regexp.MustCompile(`(^|[\s"'(=:,;\[{>])(` + pathElement + `(?:[/\\]` + pathElement + `)+[/\\]?)`)
	homeRoot       = regexp.MustCompile(`(?:/Users|/home|[A-Za-z]:\\Users)[/\\]` + pathElement)
	appBundleFile  = regexp.MustCompile(`^/?assets/[A-Za-z0-9_.-]+-[A-Za-z0-9_-]{8}\.(?:js|css|woff2?|svg|png|wasm|onnx)$`)

	hostContext   = regexp.MustCompile(`(?i)(\b(?:lookup|dial(?:ing)?(?:\s+(?:tcp|udp)[46]?)?|proxyconnect\s+tcp:|for\s+host|connect(?:ing)?\s+to|valid\s+for|denied\s+for\s+\S+\s+on)\s+)([\p{L}\p{N}](?:[\p{L}\p{N}._-]*[\p{L}\p{N}])?)`)
	userContext   = regexp.MustCompile(`(?i)(\b(?:unknown\s+user|for\s+user|as\s+user|login\s+as|unknown\s+group|denied\s+for)\s+)([\p{L}\p{N}][\p{L}\p{N}._\\$-]*)`)
	hostPort      = regexp.MustCompile(`[\p{L}\p{N}_](?:[\p{L}\p{N}._-]*[\p{L}\p{N}])?:\d{1,5}\b`)
	domainPattern = regexp.MustCompile(`[\p{L}\p{N}_](?:[\p{L}\p{N}_-]*[\p{L}\p{N}])?(?:\.[\p{L}\p{N}_](?:[\p{L}\p{N}_-]*[\p{L}\p{N}])?)+`)
	wordPattern   = regexp.MustCompile(`[\p{L}\p{N}]+`)
	sourceFile    = regexp.MustCompile(`(?i)\.(?:go|s|c|h|m|mm|java|kt|ts|tsx|js|mjs)$`)

	// Values NexTerm makes itself: ids, hashes, and its own file and folder names.
	generatedID = regexp.MustCompile(`^(?:[0-9A-HJKMNP-TV-Z]{26}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|[0-9a-f]{16,64}|\d{8}T\d{6}Z(?:-\d+)?|\.?nexterm(?:-(?:paste|helper|agent|server|desktop|upload|mark))?(?:-\d{1,4})?(?:-[0-9a-f-]{16,64})?(?:\.[0-9a-f]{4,16})?(?:\.(?:partial|gz|exe|log|db|sock|tmp|service|install|png|svg))*)$`)

	// Slashes that separate words, media types, protocol versions, our ids and source files rather than folders.
	harmlessSlash = regexp.MustCompile(`(?i)^(?:i/o|input/output|n/a|audit/history|(?:tcp|udp|ip|icmp|quic|tls)[46]?/[\x{E000}-\x{F8FF}]|[\x{E000}-\x{F8FF}]/\d+|and/or|read/write|tcp/ip|r/w|\d+/\d+|(?:application|audio|font|image|multipart|text|video)/[\w.+*-]+|[a-z]+/\d+(?:\.\d+)*|(?:asset|device|session)/[0-9A-HJKMNP-TV-Z]{26}|(?:internal|cmd|src|runtime|net|os|crypto|encoding|github\.com|golang\.org|modernc\.org|gorm\.io)/[\w./@*()-]+\.(?:go|s|ts|tsx|js)|(?:github\.com|golang\.org|modernc\.org|gorm\.io)/[\w./@*()-]+|os/(?:signal|exec|user)|net/(?:http|http/httputil|netip|url|mail|smtp|rpc|textproto)|runtime/(?:cgo|debug|metrics|pprof|trace)|encoding/(?:base64|binary|csv|gob|hex|json|pem|xml)|crypto/(?:aes|cipher|ecdsa|ed25519|rand|rsa|sha256|tls|x509)|(?:io/fs|path/filepath|sync/atomic|database/sql|log/slog))$`)

	vocabularyValue = regexp.MustCompile(`^[A-Za-z0-9_-]{0,64}$`)
	qualifiedName   = regexp.MustCompile(`^[A-Za-z0-9_.]{0,64}$`)
)

func words(list string) map[string]bool {
	out := map[string]bool{}
	for _, word := range strings.Fields(list) {
		out[word] = true
	}
	return out
}

var (
	// vocabularyKeys hold values from a fixed list of NexTerm, never user data.
	vocabularyKeys = words(`cmd err_code code stage table op component state level job operation phase carrier purpose
		status liveness method class page navigation previous_page`)
	codeKeys = words(`goroutines stack stacktrace`)
	// keyKinds are attributes that hold one private value and nothing else. Ids and everyday words stay readable.
	keyKinds = map[string]string{
		"host": "host", "hostname": "host", "server": "host", "address": "host", "addr": "host", "listen": "host",
		"clientip": "host", "remoteaddr": "host", "domain": "host", "remote": "host", "peer": "host", "endpoint": "host", "stun": "host",
		"user": "user", "username": "user", "owner": "user",
		"name": "name", "label": "name", "title": "name", "group": "name", "asset": "asset", "device": "device",
		"container": "name", "image": "name",
		"path": "path", "file": "path", "dir": "path", "folder": "path", "root": "path", "cwd": "path",
		"target": "path", "previous": "path", "logfile": "path", "filename": "path",
	}

	everydayWords = words(`a an the is was has did not no on in or and for of to at by as it this that with
		root admin administrator local localhost host hosts hostname server client user users name key file files folder path
		terminal nexterm session sessions device devices agent helper asset assets group connection connect connected network
		ssh sftp rdp vnc telnet tcp tcp4 tcp6 udp udp4 udp6 ip ipv4 ipv6 http https ws wss tls quic dns stun kex pty
		error err errno warning failed failure closed close open timeout refused reset canceled cancelled denied
		line code status exit port pid id tab level count step stage version revision generation attempt row column index offset size
		test default main new old unknown internal remote address addresses target process command stream channel handshake
		linux windows macos darwin android ios mobile desktop runner
		peer pipe broken read write input output lost shell signal socket stop stopped stopping start started starting
		running reconnect reconnecting connecting disconnect disconnected disconnecting pending queued idle ready active
		inactive done complete completed cancel aborted rejected accepted granted invalid valid missing found
		exist exists empty full busy unavailable available unreachable unsupported supported expired limit exceeded retry
		device-bound permission access operation request response reply message data byte bytes buffer memory disk space
		deadline context auth authentication login logout password passphrase credential certificate token protocol packet
		frame window terminal-closed table column database schema relation function sequence transaction lock locked
		unlocked deadlock constraint driver query goroutine task job run phase try attempts signal thread worker queue
		no-route route gateway proxy tunnel forward listen listener bind lookup dial resolve resolver
		kill killed terminated interrupted panic crash fatal debug info trace true false null nil none undefined unspecified
		open-failed update updated create created delete deleted remove removed add added list save saved load loaded sync synced`)
	quotedWords = words(`ssh sftp rdp vnc telnet tcp udp http https device local docker kubernetes linux windows darwin
		android ios amd64 arm64 true false null none password publickey keyboard-interactive ssh-ed25519 ssh-rsa rsa-sha2-256
		rsa-sha2-512 root exec shell`)
	fileErrorWords = words(`pty file folder directory tab terminal session stream connection channel database transport
		socket window port`)

	commonFolders = words(`~ . .. tmp temp var etc usr opt bin sbin dev proc sys run ptmx pts tty null home Users root private volumes
		Volumes Applications Library System lib lib64 local share .local .config .cache .ssh config nexterm NexTerm NexTerm.app
		Contents MacOS logs log debug-capture sh bash zsh fish dash ash cmd.exe powershell.exe pwsh pwsh.exe
		known_hosts authorized_keys AppData Local LocalLow Roaming Windows System32 storage emulated Android data files Download
		Documents Containers Data
		wails assets api rpc ws v1 files blob reserve auth me login logout healthz readyz livez metrics events stream poll
		runtime channel input sync push pull ids delete fleet agent relay devices device preview public replay remotedesktop
		brand mcp account accounts admin users sessions custom.js server.js index.html`)

	// appSupport is the macOS folder of application data; its name holds a space.
	appSupport = "Application Support"

	// plainExtensions name a kind of file and nothing about its content.
	plainExtensions = words(`log json jsonl txt md csv xml yaml yml toml conf cfg ini pdf doc docx xls xlsx ppt pptx png jpg
		jpeg gif svg webp mp3 mp4 mov zip gz tgz tar xz bz2 7z rar exe dll dylib so sh py js ts go rs c h java sql db sqlite
		pem key pub crt cer ppk partial tmp bak pprof out sock service html css`)

	privateSuffixes = words(`local lan home internal intranet corp private localdomain test example invalid onion arpa
		localhost wg vpn`)
	// publicHosts are hosts NexTerm contacts on every installation.
	publicHosts = words(`github.com api.github.com objects.githubusercontent.com release-assets.githubusercontent.com
		golang.org modernc.org gorm.io`)
)
