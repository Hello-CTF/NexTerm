// CSS for engines the apps still run on but Tailwind does not support: Android WebView and desktop WebView2 105-110,
// and the WebKit of iOS 15.4-16.3, macOS 12 and WebKitGTK of that age. Every rule that needs color-mix(), dvh or a
// container query gets a twin behind "@supports not (...)", so newer engines keep exactly the rules they have.

const COLOR_MIX = "(color:color-mix(in lab, red, red))";
const DVH = "(height:1dvh)";
const CONTAINER = "(container-type:inline-size)";
// A color token carries its channels in a second property, because alpha can only be added to channels.
const TOKEN = /^--(?:color|nx)-/;
const TOKEN_REF = /^var\(\s*(--(?:color|nx)-[\w-]+)\s*(?:,\s*(#[0-9a-f]{3,6})\s*)?\)$/i;

export function hexChannels(hex) {
  const digits = /^#([0-9a-f]{3}|[0-9a-f]{6})$/i.exec(hex.trim())?.[1];
  if (!digits) return null;
  const full = digits.length === 3 ? [...digits].map((d) => d + d).join("") : digits;
  return [0, 2, 4].map((at) => Number.parseInt(full.slice(at, at + 2), 16)).join(" ");
}

// The channels of a token's own value, or null for a token that is no color.
export function tokenChannels(value) {
  const ref = TOKEN_REF.exec(value.trim());
  if (!ref) return hexChannels(value);
  const fallback = ref[2] ? `, ${hexChannels(ref[2])}` : "";
  return `var(${ref[1]}-rgb${fallback})`;
}

function splitArguments(text) {
  const parts = [];
  let depth = 0;
  let from = 0;
  for (let i = 0; i < text.length; i += 1) {
    if (text[i] === "(") depth += 1;
    else if (text[i] === ")") depth -= 1;
    else if (text[i] === "," && depth === 0) {
      parts.push(text.slice(from, i).trim());
      from = i + 1;
    }
  }
  return [...parts, text.slice(from).trim()];
}

// mix gives the replacement of one color-mix(): the color with its alpha for a mix with transparent, and otherwise
// the color that has the larger share. Null means the mix cannot be written in another way; opaque names the tokens
// that have no channels.
function mix(inner, opaque) {
  const [, first, second] = splitArguments(inner);
  const share = /^(.*?)\s+((?:[\d.]+)%|var\(.*\))$/.exec(first ?? "");
  if (!share || !second) return null;
  const [, color, amount] = share;
  if (second === "transparent") {
    const token = TOKEN_REF.exec(color);
    if (token && opaque.has(token[1])) return null;
    const channels = tokenChannels(color);
    return channels && `rgb(${channels} / ${amount})`;
  }
  return Number.parseFloat(amount) >= 50 ? color : second;
}

export function withoutColorMix(value, opaque = new Set()) {
  let out = value;
  for (;;) {
    const start = out.indexOf("color-mix(");
    if (start < 0) return out;
    const open = start + "color-mix(".length;
    let end = open;
    for (let depth = 1; depth > 0; end += 1) {
      if (end >= out.length) return null;
      if (out[end] === "(") depth += 1;
      else if (out[end] === ")") depth -= 1;
    }
    const replaced = mix(out.slice(open, end - 1), opaque);
    if (replaced === null) return null;
    out = out.slice(0, start) + replaced + out.slice(end);
  }
}

// A container is never wider than the page, so what a narrow container asks for is also right on a page as narrow.
// A query for a wide container has no such twin: the narrow layout stays.
export function pageQuery(params) {
  const limit = /(?:not\s*\(\s*(?:width\s*>=|min-width\s*:)|\(\s*(?:width\s*<=|max-width\s*:))\s*([\d.]+(?:px|r?em))\s*\)$/.exec(params.trim());
  return limit && `(max-width:${limit[1]})`;
}

const twinValue = {
  [COLOR_MIX]: (decl, opaque) => {
    if (decl.value.includes("color-mix(")) {
      const value = withoutColorMix(decl.value, opaque);
      return value === null ? null : { prop: decl.prop, value };
    }
    const channels = TOKEN.test(decl.prop) ? tokenChannels(decl.value) : null;
    return channels && { prop: `${decl.prop}-rgb`, value: channels };
  },
  [DVH]: (decl) => (/\ddvh\b/.test(decl.value) ? { prop: decl.prop, value: decl.value.replace(/(\d)dvh\b/g, "$1vh") } : null),
};

export function olderEnginesCss() {
  return {
    postcssPlugin: "nexterm-older-engines",
    OnceExit(root, { AtRule }) {
      const inKeyframes = (node) => {
        for (let up = node.parent; up; up = up.parent) if (up.type === "atrule" && /keyframes$/.test(up.name)) return true;
        return false;
      };
      // Tailwind's own palette is written in oklch(). Its rules carry a fixed color for older engines, which is right
      // because no theme changes those tokens.
      const opaque = new Set();
      root.walkDecls(TOKEN, (decl) => {
        if (tokenChannels(decl.value) === null) opaque.add(decl.prop);
      });
      const rules = [];
      root.walkRules((rule) => {
        if (!inKeyframes(rule)) rules.push(rule);
      });
      for (const rule of rules) {
        for (const [feature, convert] of Object.entries(twinValue)) {
          const declarations = rule.nodes.filter((node) => node.type === "decl")
            .flatMap((decl) => {
              const twin = convert(decl, opaque);
              return twin ? [decl.clone(twin)] : [];
            });
          if (declarations.length === 0) continue;
          const twin = new AtRule({ name: "supports", params: `not ${feature}`, nodes: [] });
          twin.append(rule.clone({ nodes: declarations }));
          // Tailwind has put the rule itself behind a check for the same feature; the twin goes beside that check.
          const guard = rule.parent.type === "atrule" && rule.parent.name === "supports" && rule.parent.params.includes("color-mix(");
          (guard ? rule.parent : rule).after(twin);
        }
      }
      root.walkAtRules("container", (container) => {
        const query = pageQuery(container.params);
        if (!query) return;
        const media = new AtRule({ name: "media", params: query, nodes: [] });
        media.append(container.nodes.map((node) => node.clone()));
        const twin = new AtRule({ name: "supports", params: `not ${CONTAINER}`, nodes: [] });
        twin.append(media);
        container.after(twin);
      });
    },
  };
}
