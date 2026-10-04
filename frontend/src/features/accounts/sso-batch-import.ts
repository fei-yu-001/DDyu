// 账号补充：把 grok_bytao 等注册工具产出的批量文本解析成可导入的凭据。
// 行格式兼容三类——
//   1) email----password----sso（`----` 分隔，注册工具的标准产出）
//   2) sso=eyJ...; other=...（浏览器复制的 Cookie 片段，与后端 sanitizeSSOToken 同规则）
//   3) 纯 token（每行一个）
// 整体是 JSON 文档时原样透传，由后端解析；其余情况统一转成
// {"provider":"grok_web","accounts":[...]} 上传，以保留 email 作为账号名。

export type SsoBatchEntry = {
  name: string;
  email: string;
  token: string;
};

export type SsoBatchParseResult = {
  entries: SsoBatchEntry[];
  duplicates: number;
  invalidLines: number[];
  jsonPassthrough: boolean;
};

const minTokenLength = 20;

function sanitizeTokenLine(line: string): string {
  let value = line.trim();
  if (value.toLowerCase().startsWith("sso=")) value = value.slice("sso=".length).trim();
  const semicolon = value.indexOf(";");
  if (semicolon >= 0) value = value.slice(0, semicolon);
  return value.replace(/[\r\n\0]/g, "").trim();
}

function isUsableToken(token: string): boolean {
  return token.length >= minTokenLength && !/\s/.test(token);
}

// `----` 行：优先取以 eyJ 开头（JWT）的段，否则取最后一段无空白的长串；带 @ 的段当 email。
function parseDelimitedLine(line: string): { email: string; token: string } | null {
  const segments = line.split("----").map((part) => part.trim()).filter(Boolean);
  if (segments.length < 2) return null;
  const email = segments.find((part) => part.includes("@") && !/\s/.test(part)) ?? "";
  let token = "";
  for (const part of segments) {
    if (part.startsWith("eyJ")) {
      token = part;
      break;
    }
  }
  if (!token) {
    for (let index = segments.length - 1; index >= 0; index--) {
      if (segments[index] === email) continue;
      if (isUsableToken(segments[index])) {
        token = segments[index];
        break;
      }
    }
  }
  if (!isUsableToken(token)) return null;
  return { email, token };
}

export function parseSsoBatchText(text: string): SsoBatchParseResult {
  const trimmed = text.trim();
  if (trimmed.startsWith("{") || trimmed.startsWith("[")) {
    return { entries: [], duplicates: 0, invalidLines: [], jsonPassthrough: true };
  }
  const entries: SsoBatchEntry[] = [];
  const seen = new Set<string>();
  const invalidLines: number[] = [];
  let duplicates = 0;
  let hasContent = false;
  const lines = text.split("\n");
  for (let index = 0; index < lines.length; index++) {
    const line = lines[index].trim();
    if (!line || line.startsWith("#") || line.startsWith("//")) continue;
    hasContent = true;
    const parsed = line.includes("----") ? parseDelimitedLine(line) : null;
    const token = parsed ? parsed.token : sanitizeTokenLine(line);
    if (!isUsableToken(token)) {
      invalidLines.push(index + 1);
      continue;
    }
    if (seen.has(token)) {
      duplicates++;
      continue;
    }
    seen.add(token);
    entries.push({ name: parsed?.email ?? "", email: parsed?.email ?? "", token });
  }
  // 空文本或整段无法识别时按无内容处理，避免误报"全部无效"。
  if (!hasContent) return { entries: [], duplicates: 0, invalidLines: [], jsonPassthrough: false };
  return { entries, duplicates, invalidLines, jsonPassthrough: false };
}

export function buildSsoImportFile(result: SsoBatchParseResult, originalText: string): File {
  if (result.jsonPassthrough) {
    return new File([originalText], "grok-web-sso-accounts.json", { type: "application/json" });
  }
  const document = {
    provider: "grok_web",
    accounts: result.entries.map((entry) => ({
      name: entry.name,
      email: entry.email,
      sso_token: entry.token,
    })),
  };
  return new File([JSON.stringify(document, null, 2)], "grok-web-sso-accounts.json", { type: "application/json" });
}
