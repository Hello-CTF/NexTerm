import { assetTagValues } from "./assetSearch";
import { t } from "../../i18n";
import { joinNames, quoted } from "../../ui/listText";
import { ownError } from "../../ui/errorText";

export interface SnippetVariable {
  name: string;
  required: boolean;
  defaultValue?: string;
  multiline: boolean;
}

export type SnippetVariableValues = Readonly<Record<string, string>>;

export interface SnippetAsset {
  name: string;
  host: string | null;
  tags: string;
}

export interface SnippetTemplateAnalysis {
  hasVariables: boolean;
  usesAsset: boolean;
  variables: SnippetVariable[];
  unknownVariables: string[];
}

export interface SnippetRenderTarget {
  id: string;
  label?: string;
  asset?: SnippetAsset;
}

export interface RenderedSnippetTarget {
  id: string;
  command: string;
}

type ParsedVariable = SnippetVariable & { builtin: "name" | "host" | "tags" | "unknown" | null };

type ParsedToken = {
  variable: ParsedVariable;
};

const TOKEN_PATTERN = /\{\{\s*([^{}]*?)\s*\}\}/g;
const NAME_PATTERN = /^[\p{L}_][\p{L}\p{N}_.-]*$/u;

function builtinKind(name: string): ParsedVariable["builtin"] {
  const normalized = name.toLowerCase();
  if (!normalized.startsWith("asset.")) return null;
  if (normalized === "asset.name") return "name";
  if (normalized === "asset.host") return "host";
  if (normalized === "asset.tags") return "tags";
  return "unknown";
}

function parseToken(source: string): ParsedToken | null {
  const sections = source.split("|");
  const head = sections[0]?.trim() ?? "";
  // The first ":" or "=" ends the name; later separators belong to the default value.
  const equals = head.search(/[:=]/);
  const name = (equals >= 0 ? head.slice(0, equals) : head).trim();
  if (!NAME_PATTERN.test(name)) return null;

  let defaultValue = equals >= 0 ? head.slice(equals + 1).trim() : undefined;
  let required = true;
  let multiline = false;
  for (const section of sections.slice(1)) {
    const option = section.trim();
    if (option === "required") {
      required = true;
    } else if (option === "optional") {
      required = false;
    } else if (option === "multiline") {
      multiline = true;
    } else if (option.startsWith("default=")) {
      if (defaultValue !== undefined) throw ownError(t("Variable \"{name}\" defines a default value more than once", { name }));
      defaultValue = option.slice("default=".length).trim();
    } else {
      throw ownError(t("Variable \"{name}\" contains an unknown option \"{option}\"", { name, option }));
    }
  }

  const builtin = builtinKind(name);
  if (builtin && (defaultValue !== undefined || sections.length > 1)) {
    throw ownError(t("The built-in variable \"{name}\" does not support defaults or options", { name }));
  }
  return { variable: { name, required, defaultValue, multiline, builtin } };
}

function parseTemplate(template: string): { tokens: ParsedToken[]; variables: SnippetVariable[]; unknownVariables: string[] } {
  return parseTemplates([template]);
}

// Several templates share one variable table: a name must be defined the same way everywhere.
function parseTemplates(templates: readonly string[]): { tokens: ParsedToken[]; variables: SnippetVariable[]; unknownVariables: string[] } {
  const tokens: ParsedToken[] = [];
  const variables = new Map<string, SnippetVariable>();
  const unknownVariables = new Set<string>();
  for (const match of templates.flatMap((template) => [...template.matchAll(TOKEN_PATTERN)])) {
    const token = parseToken(match[1] ?? "");
    if (!token) continue;
    tokens.push(token);
    const { variable } = token;
    if (variable.builtin === "unknown") {
      unknownVariables.add(variable.name);
    } else if (variable.builtin === null) {
      const existing = variables.get(variable.name);
      if (existing) {
        if (
          existing.required !== variable.required ||
          existing.defaultValue !== variable.defaultValue
        ) {
          throw ownError(t("The required or default value definitions of variable \"{name}\" are inconsistent", { name: variable.name }));
        }
        existing.multiline ||= variable.multiline;
      } else {
        variables.set(variable.name, {
          name: variable.name,
          required: variable.required,
          defaultValue: variable.defaultValue,
          multiline: variable.multiline,
        });
      }
    }
  }
  return { tokens, variables: [...variables.values()], unknownVariables: [...unknownVariables] };
}

export function analyzeSnippetTemplate(template: string): SnippetTemplateAnalysis {
  const parsed = parseTemplate(template);
  return {
    hasVariables: parsed.tokens.length > 0,
    usesAsset: parsed.tokens.some((token) => token.variable.builtin !== null),
    variables: parsed.variables,
    unknownVariables: parsed.unknownVariables,
  };
}

// A multi-step snippet asks for its values once; every step renders with the same set.
export function analyzeSnippetSteps(commands: readonly string[]): SnippetTemplateAnalysis {
  const parsed = parseTemplates(commands);
  return {
    hasVariables: parsed.tokens.length > 0,
    usesAsset: parsed.tokens.some((token) => token.variable.builtin !== null),
    variables: parsed.variables,
    unknownVariables: parsed.unknownVariables,
  };
}

function assetValue(variable: ParsedVariable, asset: SnippetAsset | undefined): string {
  if (!asset) throw ownError(t("Target asset information is missing, so the built-in variable \"{name}\" cannot be resolved", { name: variable.name }));
  if (variable.builtin === "name") return asset.name;
  if (variable.builtin === "host") {
    if (!asset.host) throw ownError(t("The target asset has no host address, so the built-in variable \"{name}\" cannot be resolved", { name: variable.name }));
    return asset.host;
  }
  if (variable.builtin === "tags") return assetTagValues(asset.tags).join(", ");
  throw ownError(t("Unknown variable \"{name}\"", { name: variable.name }));
}

function customValue(variable: ParsedVariable, values: SnippetVariableValues): string {
  const provided = Object.prototype.hasOwnProperty.call(values, variable.name);
  const value = provided ? values[variable.name] : variable.defaultValue;
  if (value === undefined) {
    if (variable.required) throw ownError(t("Missing required variable \"{name}\"", { name: variable.name }));
    return "";
  }
  if (variable.required && value.length === 0) throw ownError(t("The required variable \"{name}\" cannot be empty", { name: variable.name }));
  if (!variable.multiline && /[\r\n]/.test(value)) {
    throw ownError(t("Variable \"{name}\" is a single-line variable; its value cannot contain line breaks", { name: variable.name }));
  }
  return value;
}

export function renderSnippetTemplate(
  template: string,
  values: SnippetVariableValues = {},
  asset?: SnippetAsset,
): string {
  const parsed = parseTemplate(template);
  if (parsed.tokens.length === 0) return template;
  if (parsed.unknownVariables.length > 0) {
    throw ownError(t("Unknown variables: {join}", { join: joinNames(parsed.unknownVariables.map((name) => quoted(name))) }));
  }
  const definitions = new Map(parsed.variables.map((variable) => [variable.name, variable]));
  return template.replace(TOKEN_PATTERN, (raw, source: string) => {
    const token = parseToken(source);
    if (!token) return raw;
    const { variable } = token;
    if (variable.builtin) return assetValue(variable, asset);
    const definition = definitions.get(variable.name);
    if (!definition) throw ownError(t("Unknown variable \"{name}\"", { name: variable.name }));
    return customValue({ ...variable, ...definition, builtin: null }, values);
  });
}

export function renderSnippetForTargets(
  template: string,
  values: SnippetVariableValues,
  targets: readonly SnippetRenderTarget[],
): RenderedSnippetTarget[] {
  return targets.map((target) => {
    try {
      return { id: target.id, command: renderSnippetTemplate(template, values, target.asset) };
    } catch (cause) {
      const message = cause instanceof Error ? cause.message : String(cause);
      throw ownError(t("Target \"{value}\": {message}", { value: target.label ?? target.id, message }));
    }
  });
}
