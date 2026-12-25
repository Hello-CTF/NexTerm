import assert from "node:assert/strict";
import { createRequire } from "node:module";
import test from "node:test";
import { olderEnginesCss, pageQuery, withoutColorMix } from "./vite-older-engines.mjs";

// postcss is a dependency of Vite, not of this project.
const require = createRequire(import.meta.url);
const postcss = createRequire(require.resolve("vite"))("postcss");
const NO_MIX = "@supports not (color:color-mix(in lab, red, red))";

const built = (css) => postcss([olderEnginesCss()]).process(css, { from: undefined }).css.replace(/\s+/g, " ").replace(/\s*([{}])\s*/g, "$1");

test("a mix with transparent keeps the token, so the light theme and accents reach older engines", () => {
  const css = built(":root{--color-a:#0a141e;--nx-b:var(--color-a)} .x{background:color-mix(in oklab, var(--nx-b) 60%, transparent)}");
  assert.ok(css.includes(`${NO_MIX}{:root{--color-a-rgb:10 20 30;--nx-b-rgb:var(--color-a-rgb)}`), css);
  assert.ok(css.includes(`${NO_MIX}{.x{background:rgb(var(--nx-b-rgb) / 60%)}`), css);
});

test("the rule for newer engines stays as it was", () => {
  const rule = ".x{color:color-mix(in srgb, var(--nx-fg) 40%, transparent)}";
  assert.ok(built(rule).startsWith(rule), built(rule));
});

test("the twin follows the check that Tailwind puts around its own mix", () => {
  const css = built(".x{color:#111} @supports (color:color-mix(in lab, red, red)){.x{color:color-mix(in oklab, var(--color-a) 5%, transparent)}}");
  assert.match(css, /transparent\)\}\}@supports not \(color:color-mix\(in lab, red, red\)\)\{\.x\{color:rgb\(var\(--color-a-rgb\) \/ 5%\)/);
});

test("a token without channels keeps the fixed color that Tailwind gives its rule", () => {
  const css = ":root{--color-a:oklch(27.9% 0.077 45.635)} .x{color:#461901} @supports (color:color-mix(in lab, red, red)){.x{color:color-mix(in oklab, var(--color-a) 5%, transparent)}}";
  assert.equal(built(css), css.replace(/\s*([{}])\s*/g, "$1"));
});

test("two colors become the one with the larger share, and unknown colors stay untouched", () => {
  assert.equal(withoutColorMix("1px solid color-mix(in srgb, var(--color-a) 30%, var(--nx-b))"), "1px solid var(--nx-b)");
  assert.equal(withoutColorMix("color-mix(in srgb, var(--nx-a,#60a5fa) 18%, transparent)"), "rgb(var(--nx-a-rgb, 96 165 250) / 18%)");
  assert.equal(withoutColorMix("color-mix(in oklab, currentcolor 50%, transparent)"), null);
});

test("dvh falls back to vh", () => {
  assert.ok(built(".x{height:min(60dvh,20px);color:red}").includes("@supports not (height:1dvh){.x{height:min(60vh,20px)}"));
});

test("a query for a narrow container also asks the page, one for a wide container does not", () => {
  assert.equal(pageQuery("term (width<=560px)"), "(max-width:560px)");
  assert.equal(pageQuery("not (min-width: 640px)"), "(max-width:640px)");
  assert.equal(pageQuery("settings (width>=60rem)"), null);
  assert.ok(built("@container (max-width:400px){.x{color:red}}").includes("@supports not (container-type:inline-size){@media (max-width:400px){"));
});

test("keyframes are left alone", () => {
  const css = "@keyframes k{from{height:1dvh}}";
  assert.equal(built(css), css);
});
