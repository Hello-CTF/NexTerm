#!/usr/bin/env bash
# Proves on a real Mac what the permission fix relies on: macOS keeps a grant while the program still satisfies the
# code requirement stored with it. Two different builds signed with one self-signed certificate must satisfy each
# other's requirement; two ad-hoc builds must not. The certificate and keychain are throwaway.
set -euo pipefail
[ "$(uname -s)" = Darwin ] || { echo "macos-signing-check: needs macOS" >&2; exit 2; }

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
work="$(mktemp -d)"
keychain="$work/check.keychain-db"
saved=()
while IFS= read -r line; do saved+=("$line"); done < <(security list-keychains -d user | sed -e 's/^ *"//' -e 's/"$//')
cleanup() {
  security list-keychains -d user -s ${saved[@]+"${saved[@]}"} || true
  security delete-keychain "$keychain" 2>/dev/null || true
  rm -rf "$work"
}
trap cleanup EXIT

cat > "$work/openssl.cnf" <<'CNF'
[req]
distinguished_name = dn
x509_extensions = ext
prompt = no
[dn]
CN = NexTerm Signing Check
[ext]
basicConstraints = critical,CA:false
keyUsage = critical,digitalSignature
extendedKeyUsage = critical,codeSigning
CNF
/usr/bin/openssl req -x509 -newkey rsa:2048 -nodes -days 2 -config "$work/openssl.cnf" -keyout "$work/key.pem" -out "$work/cert.pem" 2>/dev/null
/usr/bin/openssl pkcs12 -export -inkey "$work/key.pem" -in "$work/cert.pem" -out "$work/check.p12" -passout pass:check
security create-keychain -p check "$keychain"
security unlock-keychain -p check "$keychain"
security import "$work/check.p12" -k "$keychain" -P check -T /usr/bin/codesign
security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k check "$keychain" >/dev/null
security list-keychains -d user -s "$keychain" ${saved[@]+"${saved[@]}"}

identifier="$(node --input-type=module -e 'const m = await import(process.argv[1]); process.stdout.write(m.DARWIN_TOOL_IDENTIFIER)' "$root/scripts/lib/macos-signing.mjs")"
for build in 1 2; do
  (cd "$root" && CGO_ENABLED=0 go build -ldflags "-X github.com/Hello-CTF/NexTerm/internal/version.Version=0.0.$build" -o "$work/tool-$build" ./cmd/nexterm-helper)
  cp "$work/tool-$build" "$work/adhoc-$build"
  codesign --force --sign "NexTerm Signing Check" --identifier "$identifier" "$work/tool-$build"
  codesign --force --sign - --identifier "$identifier" "$work/adhoc-$build"
done
hash_of() { codesign -d -vvv "$1" 2>&1 | sed -n 's/^CDHash=//p'; }
[ "$(hash_of "$work/tool-1")" != "$(hash_of "$work/tool-2")" ] || { echo "the two builds are identical; the check proves nothing" >&2; exit 1; }

requirement_of() { codesign -d -r- "$1" 2>/dev/null | sed -n 's/^#\{0,1\} *designated => //p'; }
signed="$(requirement_of "$work/tool-1")"
adhoc="$(requirement_of "$work/adhoc-1")"
echo "certificate requirement: $signed"
echo "ad-hoc requirement: $adhoc"
[ -n "$signed" ] && [ -n "$adhoc" ] || { echo "codesign printed no designated requirement" >&2; exit 1; }
codesign --verify --strict -R="$signed" "$work/tool-2" || { echo "an update signed with the same certificate does not satisfy the earlier requirement" >&2; exit 1; }
if codesign --verify --strict -R="$adhoc" "$work/adhoc-2" 2>/dev/null; then
  echo "an ad-hoc update satisfies the earlier requirement; the check does not tell them apart" >&2
  exit 1
fi
echo "macos-signing-check: an update keeps the code requirement only with the certificate signature"
