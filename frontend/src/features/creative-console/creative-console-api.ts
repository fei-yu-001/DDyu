export type ChatMessage = {
  role: "system" | "user" | "assistant";
  content: string;
};

export type ReasoningEffort = "auto" | "none" | "low" | "medium" | "high" | "xhigh";

export type ChatToolActivity = {
  id: string;
  type: string;
  name: string;
  status: "in_progress" | "completed" | "failed";
  detail: string;
};

export type ChatStreamSnapshot = {
  text: string;
  reasoning: string;
  tools: ChatToolActivity[];
};

export type ChatResponseResult = ChatStreamSnapshot;

export type ImageResult = {
  url: string;
  revisedPrompt?: string;
};

export type VideoStatus = {
  status: "pending" | "done" | "failed";
  model?: string;
  progress: number;
  video?: { url: string; duration?: number; respectModeration?: boolean };
  error?: { code?: string; message: string };
};

class CreativeApiError extends Error {
  readonly status: number;
  readonly code?: string;

  constructor(status: number, message: string, code?: string) {
    super(message);
    this.name = "CreativeApiError";
    this.status = status;
    this.code = code;
  }
}

type RequestOptions = {
  method?: "GET" | "POST";
  body?: Record<string, unknown>;
  signal?: AbortSignal;
};

export async function createChatResponse(input: {
  apiKey: string;
  model: string;
  messages: ChatMessage[];
  promptCacheKey?: string;
  reasoningEffort: ReasoningEffort;
  webSearch: boolean;
  xSearch: boolean;
  onUpdate?: (snapshot: ChatStreamSnapshot) => void;
  signal?: AbortSignal;
}): Promise<ChatResponseResult> {
  const body: Record<string, unknown> = {
    model: input.model,
    input: input.messages.map(({ role, content }) => ({ role, content })),
    stream: true,
    store: false,
  };
  if (input.promptCacheKey) body.prompt_cache_key = input.promptCacheKey;
  if (input.reasoningEffort === "auto") body.reasoning = { summary: "auto" };
  else if (input.reasoningEffort !== "none") body.reasoning = { effort: input.reasoningEffort, summary: "auto" };
  else body.reasoning = { effort: "none" };
  const tools: Array<{ type: string }> = [];
  if (input.webSearch) tools.push({ type: "web_search" });
  if (input.xSearch) tools.push({ type: "x_search" });
  if (tools.length > 0) body.tools = tools;
  return publicResponsesStream(input.apiKey, body, input.onUpdate, input.signal);
}

export async function generateImage(input: {
  apiKey: string;
  model: string;
  prompt: string;
  count: number;
  aspectRatio: string;
  resolution: string;
  quality?: "low" | "medium";
  signal?: AbortSignal;
}): Promise<ImageResult[]> {
  const payload = await publicApiRequest(
    input.apiKey,
    "/images/generations",
    {
      method: "POST",
      body: {
        model: input.model,
        prompt: input.prompt,
        n: input.count,
        aspect_ratio: input.aspectRatio,
        resolution: input.resolution,
        ...(input.quality ? { quality: input.quality } : {}),
        response_format: "url",
        stream: false,
      },
      signal: input.signal,
    },
  );
  const images = readImages(payload);
  if (images.length === 0) throw new CreativeApiError(200, "The image response did not contain any images", "invalid_response");
  return images.map((image) => ({ ...image, url: resolveMediaURL(image.url) }));
}

export async function editImage(input: {
  apiKey: string;
  model: string;
  prompt: string;
  imageURL: string;
  count: number;
  aspectRatio: string;
  resolution: string;
  quality?: "low" | "medium";
  signal?: AbortSignal;
}): Promise<ImageResult[]> {
  const payload = await publicApiRequest(
    input.apiKey,
    "/images/edits",
    {
      method: "POST",
      body: {
        model: input.model,
        prompt: input.prompt,
        // 网关只接受 image.url（file_id 返回 unsupported_parameter），但该地址由网关服务端
        // 代抓、再转存上游，因此公网地址与 data:image/...;base64 内联都可用。
        image: { url: input.imageURL },
        n: input.count,
        aspect_ratio: input.aspectRatio,
        resolution: input.resolution,
        ...(input.quality ? { quality: input.quality } : {}),
        response_format: "url",
        stream: false,
      },
      signal: input.signal,
    },
  );
  const images = readImages(payload);
  if (images.length === 0) throw new CreativeApiError(200, "The image response did not contain any images", "invalid_response");
  return images.map((image) => ({ ...image, url: resolveMediaURL(image.url) }));
}

// 图编输入接受 data:image/...;base64 内联：网关服务端会把它解码后转存上游，
// 所以本机生成的图片不必先变成公网地址就能返工。上限是服务端 maxBodyBytes（32 MiB）
// 扣除 base64 的 4/3 膨胀后的安全值。
const maxInlineImageBytes = 16 << 20;

export async function readImageAsDataURI(source: string | Blob): Promise<string> {
  const blob = typeof source === "string" ? await fetchImageBlob(source) : source;
  if (blob.size > maxInlineImageBytes) {
    throw new CreativeApiError(413, `The image exceeds the ${maxInlineImageBytes >> 20} MiB inline limit`, "image_too_large");
  }
  const mimeType = blob.type.split(";")[0];
  if (!mimeType.startsWith("image/")) {
    throw new CreativeApiError(200, "The source is not an image", "invalid_image");
  }
  const base64 = await new Promise<string>((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result).split(",")[1] ?? "");
    reader.onerror = () => reject(new CreativeApiError(500, "Failed to read the image", "invalid_response"));
    reader.readAsDataURL(blob);
  });
  if (!base64) throw new CreativeApiError(200, "The image is empty", "invalid_image");
  return `data:${mimeType};base64,${base64}`;
}

async function fetchImageBlob(url: string): Promise<Blob> {
  const response = await fetch(url, { credentials: "same-origin" });
  if (!response.ok) {
    throw new CreativeApiError(response.status, response.statusText || `HTTP ${response.status}`);
  }
  return response.blob();
}

// 图编底图的最终形态：同源（含网关自己的媒体地址）一律读成 Base64 内联，
// 因为服务端抓取地址时带 SSRF 校验，读不到本机 HTTP 地址；公网地址则原样交给服务端。
export async function resolveEditImageURL(value: string): Promise<string> {
  const trimmed = value.trim();
  if (trimmed.startsWith("data:")) return trimmed;
  let target: URL;
  try {
    target = new URL(trimmed, window.location.origin);
  } catch {
    return trimmed;
  }
  if (target.origin !== window.location.origin) return trimmed;
  return readImageAsDataURI(target.href);
}

export type ClientInputAsset = {
  fileId: string;
  kind: string;
  mimeType: string;
  sizeBytes: number;
  expiresAt: string;
  /** 带短期签名的读取地址；图编等需要上游直接抓取图片的场景会用到。 */
  url: string;
};

function readInputAsset(payload: unknown): ClientInputAsset {
  const value = isRecord(payload) && isRecord(payload.data) ? payload.data : payload;
  if (!isRecord(value) || typeof value.fileId !== "string") {
    throw new CreativeApiError(200, "The media input response was invalid", "invalid_response");
  }
  return {
    fileId: value.fileId,
    kind: typeof value.kind === "string" ? value.kind : "",
    mimeType: typeof value.mimeType === "string" ? value.mimeType : "",
    sizeBytes: typeof value.sizeBytes === "number" ? value.sizeBytes : 0,
    expiresAt: typeof value.expiresAt === "string" ? value.expiresAt : "",
    url: typeof value.url === "string" ? value.url : "",
  };
}

// 上传本地图片/视频到带 TTL 的临时输入区。走客户端密钥鉴权的 /v1 端点，
// 因此创意工坊无需管理员登录态；不要手动设置 Content-Type，浏览器要带 multipart 边界。
export async function uploadClientInput(apiKey: string, file: File): Promise<ClientInputAsset> {
  const form = new FormData();
  form.append("file", file, file.name);
  const response = await fetch("/v1/media/inputs/upload", {
    method: "POST",
    headers: new Headers({ Accept: "application/json", Authorization: `Bearer ${apiKey}` }),
    body: form,
  });
  const text = await response.text();
  if (!response.ok) {
    const error = readError(parseJSON(text));
    throw new CreativeApiError(response.status, error.message ?? (text.trim() || response.statusText || `HTTP ${response.status}`), error.code);
  }
  return readInputAsset(parseJSON(text));
}

// 从远端 URL 导入一张图片到临时输入区（SSRF 防护与 MIME 校验在服务端完成）。
export async function importClientInput(apiKey: string, url: string): Promise<ClientInputAsset> {
  const payload = await publicApiRequest(apiKey, "/media/inputs/import", { method: "POST", body: { url } });
  return readInputAsset(payload);
}

export type ClientModel = {
  id: string;
  capability: string;
  /** 选项展示名；缺省用 id。本地模型用「xxx（本地）」与账号池模型区分。 */
  label?: string;
};

// 本地 AI 通道模型带 local: 前缀，避免与账号池模型同名冲突。
export const LOCAL_MODEL_PREFIX = "local:";

export function isLocalModel(modelId: string): boolean {
  return modelId.startsWith(LOCAL_MODEL_PREFIX);
}

// listLocalModels 列出本机 grok CLI 直连通道（/v1/local-ai）可用的模型。
// 通道未启用（404）或后端未登录（503）时静默返回空列表——本地 AI 是可选能力，
// 不应在创意工坊顶栏报错打扰账号池用户。
export async function listLocalModels(input: { apiKey: string; signal?: AbortSignal }): Promise<ClientModel[]> {
  try {
    const payload = await publicApiRequest(input.apiKey, "/local-ai/models", { method: "GET" });
    if (!isRecord(payload) || !Array.isArray(payload.data)) return [];
    return payload.data.flatMap((item) => {
      if (!isRecord(item) || typeof item.id !== "string") return [];
      const id = item.id.trim();
      if (!id) return [];
      return [{ id: `${LOCAL_MODEL_PREFIX}${id}`, capability: "chat", label: `${id}（本地）` }];
    });
  } catch (error) {
    if (error instanceof CreativeApiError && (error.status === 404 || error.status === 503)) return [];
    throw error;
  }
}

// listClientModels 列出当前客户端密钥可用的模型。走 /v1/models（OpenAI 兼容形状），
// 不依赖管理端接口，因此创意工坊不需要管理员登录态。
export async function listClientModels(input: { apiKey: string; signal?: AbortSignal }): Promise<ClientModel[]> {
  const payload = await publicApiRequest(input.apiKey, "/models", { method: "GET", signal: input.signal });
  if (!isRecord(payload) || !Array.isArray(payload.data)) {
    throw new CreativeApiError(200, "The model list response was invalid", "invalid_response");
  }
  return payload.data.flatMap((item) => {
    if (!isRecord(item) || typeof item.id !== "string") return [];
    return [{ id: item.id, capability: typeof item.capability === "string" ? item.capability : "" }];
  });
}

export async function createVideo(input: {
  apiKey: string;
  model: string;
  prompt: string;
  imageURL?: string;
  imageFileID?: string;
  referenceImages?: Array<{ url?: string; fileId?: string }>;
  referenceVoiceIds?: string[];
  duration: number;
  aspectRatio: string;
  resolution: string;
  signal?: AbortSignal;
}): Promise<string> {
  const body: Record<string, unknown> = {
    model: input.model,
    prompt: input.prompt,
    duration: input.duration,
    aspect_ratio: input.aspectRatio,
    resolution: input.resolution,
  };
  if (input.imageFileID) body.image = { file_id: input.imageFileID };
  else if (input.imageURL) body.image = { url: input.imageURL };
  if (input.referenceImages && input.referenceImages.length > 0) {
    body.reference_images = input.referenceImages.map((item) => {
      if (item.fileId) return { file_id: item.fileId };
      return { url: item.url };
    });
  }
  if (input.referenceVoiceIds && input.referenceVoiceIds.length > 0) {
    body.reference_audios = input.referenceVoiceIds.map((voiceId) => ({ voice_id: voiceId }));
  }
  const payload = await publicApiRequest(
    input.apiKey,
    "/videos/generations",
    { method: "POST", body, signal: input.signal },
  );
  const requestId = readVideoRequestID(payload);
  if (!requestId) {
    throw new CreativeApiError(200, "The video response did not contain a request ID", "invalid_response");
  }
  return requestId;
}

export async function editVideo(input: {
  apiKey: string;
  model: string;
  prompt: string;
  videoURL?: string;
  videoFileID?: string;
  signal?: AbortSignal;
}): Promise<string> {
  const payload = await publicApiRequest(
    input.apiKey,
    "/videos/edits",
    {
      method: "POST",
      body: {
        model: input.model,
        prompt: input.prompt,
        video: input.videoFileID ? { file_id: input.videoFileID } : { url: input.videoURL },
      },
      signal: input.signal,
    },
  );
  const requestId = readVideoRequestID(payload);
  if (!requestId) {
    throw new CreativeApiError(200, "The video response did not contain a request ID", "invalid_response");
  }
  return requestId;
}

export async function extendVideo(input: {
  apiKey: string;
  model: string;
  prompt: string;
  videoURL?: string;
  videoFileID?: string;
  duration?: number;
  signal?: AbortSignal;
}): Promise<string> {
  const body: Record<string, unknown> = {
    model: input.model,
    prompt: input.prompt,
    video: input.videoFileID ? { file_id: input.videoFileID } : { url: input.videoURL },
  };
  if (typeof input.duration === "number") body.duration = input.duration;
  const payload = await publicApiRequest(
    input.apiKey,
    "/videos/extensions",
    { method: "POST", body, signal: input.signal },
  );
  const requestId = readVideoRequestID(payload);
  if (!requestId) {
    throw new CreativeApiError(200, "The video response did not contain a request ID", "invalid_response");
  }
  return requestId;
}

export async function getVideo(input: {
  apiKey: string;
  requestId: string;
  signal?: AbortSignal;
}): Promise<VideoStatus> {
  const payload = await publicApiRequest(
    input.apiKey,
    `/videos/${encodeURIComponent(input.requestId)}`,
    { method: "GET", signal: input.signal },
  );
  const status = readVideoStatus(payload);
  return status.video ? { ...status, video: { ...status.video, url: resolveMediaURL(status.video.url) } } : status;
}


// Console 语音链路（TTS / STT / 音色列表）已随渠道裁剪下线，对应客户端封装一并移除：
// /v1/tts、/v1/stt、/v1/tts/voices 在本部署中不再存在，保留调用只会得到 404。

async function publicApiRequest(apiKey: string, path: string, options: RequestOptions): Promise<unknown> {
  const headers = new Headers({ Accept: "application/json", Authorization: `Bearer ${apiKey}` });
  let body: string | undefined;
  if (options.body) {
    headers.set("Content-Type", "application/json");
    body = JSON.stringify(options.body);
  }
  const response = await fetch(`/v1${path}`, {
    method: options.method ?? "GET",
    headers,
    body,
    signal: options.signal,
  });
  const responseText = await response.text();
  let payload: unknown = null;
  if (responseText) {
    try {
      payload = JSON.parse(responseText);
    } catch {
      payload = null;
    }
  }
  if (!response.ok) {
    const error = readError(payload);
    const fallback = responseText.trim() || response.statusText || `HTTP ${response.status}`;
    throw new CreativeApiError(response.status, error.message ?? fallback, error.code);
  }
  if (payload === null) throw new CreativeApiError(response.status, "The API returned a non-JSON response", "invalid_response");
  return payload;
}

async function publicResponsesStream(apiKey: string, body: Record<string, unknown>, onUpdate?: (snapshot: ChatStreamSnapshot) => void, signal?: AbortSignal): Promise<ChatResponseResult> {
  const response = await fetch("/v1/responses", {
    method: "POST",
    headers: new Headers({ Accept: "text/event-stream", Authorization: `Bearer ${apiKey}`, "Content-Type": "application/json" }),
    body: JSON.stringify(body),
    signal,
  });
  if (!response.ok) {
    const responseText = await response.text();
    const payload = parseJSON(responseText);
    const error = readError(payload);
    throw new CreativeApiError(response.status, error.message ?? (responseText.trim() || response.statusText || `HTTP ${response.status}`), error.code);
  }
  if (!response.headers.get("content-type")?.includes("text/event-stream")) {
    const responseText = await response.text();
    const payload = parseJSON(responseText);
    const text = readResponseText(payload);
    const reasoning = readResponseReasoning(payload);
    const tools = readResponseTools(payload);
    if (!text && !reasoning && tools.length === 0) throw new CreativeApiError(response.status, "The Responses API did not return any displayable output", "invalid_response");
    return { text, reasoning, tools };
  }
  if (!response.body) throw new CreativeApiError(response.status, "The Responses API stream was empty", "invalid_response");

  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";
  let text = "";
  let reasoning = "";
  const tools = new Map<string, ChatToolActivity>();
  const snapshot = (): ChatStreamSnapshot => ({ text, reasoning, tools: Array.from(tools.values()) });
  const emit = () => onUpdate?.(snapshot());
  const applyEnvelope = (payload: unknown) => {
    const finalText = readResponseText(payload);
    const finalReasoning = readResponseReasoning(payload);
    const finalTools = readResponseTools(payload);
    if (finalText) text = finalText;
    if (finalReasoning) reasoning = finalReasoning;
    for (const tool of finalTools) tools.set(tool.id, tool);
  };
  const consume = (block: string) => {
    const data = block.split("\n").filter((line) => line.startsWith("data:")).map((line) => line.slice(5).trimStart()).join("\n");
    if (!data || data === "[DONE]") return;
    const payload = parseJSON(data);
    if (!isRecord(payload)) return;
    const type = typeof payload.type === "string" ? payload.type : "";
    if (type === "response.output_text.delta" && typeof payload.delta === "string") {
      text += payload.delta;
      emit();
      return;
    }
    if (type === "response.output_text.done" && typeof payload.text === "string") {
      text = payload.text;
      emit();
      return;
    }
    if ((type === "response.reasoning_summary_text.delta" || type === "response.reasoning_text.delta") && typeof payload.delta === "string") {
      reasoning += payload.delta;
      emit();
      return;
    }
    if ((type === "response.reasoning_summary_text.done" || type === "response.reasoning_text.done") && typeof payload.text === "string") {
      reasoning = payload.text;
      emit();
      return;
    }
    if (type === "response.output_item.added" || type === "response.output_item.done") {
      const item = isRecord(payload.item) ? payload.item : undefined;
      if (!item) return;
      if (item.type === "message") {
        const itemText = readContentText(item.content);
        if (type === "response.output_item.done" && itemText) text = itemText;
      } else if (item.type === "reasoning") {
        const itemReasoning = readReasoningItem(item);
        if (itemReasoning) reasoning = itemReasoning;
      } else {
        const tool = readToolItem(item, type === "response.output_item.done" ? "completed" : "in_progress");
        if (tool) tools.set(tool.id, tool);
      }
      emit();
      return;
    }
    if (type === "response.function_call_arguments.delta" || type === "response.custom_tool_call_input.delta") {
      updateToolDetail(tools, payload, typeof payload.delta === "string" ? payload.delta : "", true);
      emit();
      return;
    }
    if (type === "response.function_call_arguments.done" || type === "response.custom_tool_call_input.done") {
      const detail = typeof payload.arguments === "string" ? payload.arguments : typeof payload.input === "string" ? payload.input : "";
      updateToolDetail(tools, payload, detail, false);
      emit();
      return;
    }
    if (type === "response.created" || type === "response.in_progress" || type === "response.completed" || type === "response.incomplete") {
      const responsePayload = isRecord(payload.response) ? payload.response : undefined;
      if (type === "response.completed" || type === "response.incomplete") {
        applyEnvelope(responsePayload);
        emit();
      }
      if (type === "response.incomplete") {
        throw new CreativeApiError(response.status, readIncompleteReason(responsePayload) || "The response ended before completion", "incomplete_response");
      }
      return;
    }
    if (type === "response.failed" || type === "error") {
      const error = readError(isRecord(payload.response) ? payload.response : payload);
      throw new CreativeApiError(response.status, error.message ?? "The Responses API stream failed", error.code);
    }
  };

  while (true) {
    const { done, value } = await reader.read();
    buffer = (buffer + decoder.decode(value, { stream: !done })).replaceAll("\r\n", "\n");
    let boundary = buffer.indexOf("\n\n");
    while (boundary >= 0) {
      consume(buffer.slice(0, boundary));
      buffer = buffer.slice(boundary + 2);
      boundary = buffer.indexOf("\n\n");
    }
    if (done) break;
  }
  if (buffer.trim()) consume(buffer);
  if (!text.trim() && !reasoning.trim() && tools.size === 0) throw new CreativeApiError(response.status, "The Responses API did not return any displayable output", "invalid_response");
  return snapshot();
}

// createLocalChatResponse 走 /v1/local-ai/chat/completions（OpenAI 兼容 SSE），
// 服务端在部署机上以 headless 模式运行 grok CLI。reasoning/搜索等网关专属参数不适用。
export async function createLocalChatResponse(input: {
  apiKey: string;
  model: string;
  messages: ChatMessage[];
  onUpdate?: (snapshot: ChatStreamSnapshot) => void;
  signal?: AbortSignal;
}): Promise<ChatResponseResult> {
  const response = await fetch("/v1/local-ai/chat/completions", {
    method: "POST",
    headers: new Headers({ Accept: "text/event-stream", Authorization: `Bearer ${input.apiKey}`, "Content-Type": "application/json" }),
    body: JSON.stringify({
      model: input.model.slice(LOCAL_MODEL_PREFIX.length),
      messages: input.messages,
      stream: true,
    }),
    signal: input.signal,
  });
  if (!response.ok) {
    const responseText = await response.text();
    const payload = parseJSON(responseText);
    const error = readError(payload);
    throw new CreativeApiError(response.status, error.message ?? (responseText.trim() || response.statusText || `HTTP ${response.status}`), error.code);
  }
  if (!response.body) throw new CreativeApiError(response.status, "The local AI stream was empty", "invalid_response");

  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";
  let text = "";
  let reasoning = "";
  let streamError: string | null = null;
  const snapshot = (): ChatStreamSnapshot => ({ text, reasoning, tools: [] });
  const emit = () => input.onUpdate?.(snapshot());
  const consume = (block: string) => {
    const data = block.split("\n").filter((line) => line.startsWith("data:")).map((line) => line.slice(5).trimStart()).join("\n");
    if (!data || data === "[DONE]") return;
    const payload = parseJSON(data);
    if (!isRecord(payload)) return;
    if (isRecord(payload.error) && typeof payload.error.message === "string") {
      streamError = payload.error.message;
      return;
    }
    const firstChoice = Array.isArray(payload.choices) ? payload.choices[0] : undefined;
    const delta = isRecord(firstChoice) ? firstChoice.delta : undefined;
    if (!isRecord(delta)) return;
    if (typeof delta.content === "string" && delta.content) {
      text += delta.content;
      emit();
    }
    if (typeof delta.reasoning_content === "string" && delta.reasoning_content) {
      reasoning += delta.reasoning_content;
      emit();
    }
  };

  while (true) {
    const { done, value } = await reader.read();
    buffer = (buffer + decoder.decode(value, { stream: !done })).replaceAll("\r\n", "\n");
    let boundary = buffer.indexOf("\n\n");
    while (boundary >= 0) {
      consume(buffer.slice(0, boundary));
      buffer = buffer.slice(boundary + 2);
      boundary = buffer.indexOf("\n\n");
    }
    if (done) break;
  }
  if (buffer.trim()) consume(buffer);
  if (streamError) throw new CreativeApiError(200, streamError, "local_ai_failed");
  if (!text.trim() && !reasoning.trim()) throw new CreativeApiError(200, "The local AI did not return any displayable output", "invalid_response");
  return snapshot();
}

function resolveMediaURL(value: string): string {
  const url = value.trim();
  if (!url || url.startsWith("data:") || url.startsWith("blob:")) return url;
  try {
    const browserOrigin = typeof window === "undefined" ? "http://localhost" : window.location.origin;
    const resolved = new URL(url, `${browserOrigin}/`);
    if (resolved.pathname.startsWith("/v1/media/images/")) {
      return `${resolved.pathname}${resolved.search}${resolved.hash}`;
    }
    return resolved.origin === browserOrigin ? `${resolved.pathname}${resolved.search}${resolved.hash}` : resolved.toString();
  } catch {
    return url;
  }
}

function readVideoRequestID(payload: unknown): string {
  return isRecord(payload) && typeof payload.request_id === "string" ? payload.request_id.trim() : "";
}

function readResponseText(payload: unknown): string {
  if (!isRecord(payload)) return "";
  if (typeof payload.output_text === "string" && payload.output_text.trim()) return payload.output_text.trim();
  if (!Array.isArray(payload.output)) return "";
  return payload.output.flatMap((item) => {
    if (!isRecord(item) || item.type !== "message") return [];
    return [readContentText(item.content)];
  }).filter(Boolean).join("\n").trim();
}

function readResponseReasoning(payload: unknown): string {
  if (!isRecord(payload) || !Array.isArray(payload.output)) return "";
  return payload.output.flatMap((item) => {
    if (!isRecord(item) || item.type !== "reasoning") return [];
    return [readReasoningItem(item)];
  }).filter(Boolean).join("\n").trim();
}

function readResponseTools(payload: unknown): ChatToolActivity[] {
  if (!isRecord(payload) || !Array.isArray(payload.output)) return [];
  return payload.output.flatMap((item) => {
    if (!isRecord(item) || item.type === "message" || item.type === "reasoning") return [];
    const tool = readToolItem(item, "completed");
    return tool ? [tool] : [];
  });
}

function readReasoningItem(item: Record<string, unknown>): string {
  const summary = readContentText(item.summary);
  return summary || readContentText(item.content);
}

function readToolItem(item: Record<string, unknown>, fallbackStatus: ChatToolActivity["status"]): ChatToolActivity | null {
  const type = typeof item.type === "string" ? item.type.trim() : "";
  if (!type) return null;
  const id = firstString(item.id, item.call_id) || `${type}-${firstString(item.name) || "tool"}`;
  const name = firstString(item.name) || toolNameFromType(type);
  const action = isRecord(item.action) ? item.action : undefined;
  const detail = firstString(item.arguments, item.input, action?.query, item.query);
  return { id, type, name, status: readToolStatus(item.status, fallbackStatus), detail };
}

function updateToolDetail(tools: Map<string, ChatToolActivity>, payload: Record<string, unknown>, detail: string, append: boolean): void {
  const id = firstString(payload.item_id, payload.call_id);
  if (!id) return;
  const current = tools.get(id) ?? { id, type: "function_call", name: "tool", status: "in_progress" as const, detail: "" };
  tools.set(id, { ...current, detail: append ? current.detail + detail : detail || current.detail });
}

function readToolStatus(value: unknown, fallback: ChatToolActivity["status"]): ChatToolActivity["status"] {
  if (value === "completed") return "completed";
  if (value === "failed" || value === "incomplete") return "failed";
  if (value === "in_progress" || value === "searching") return "in_progress";
  return fallback;
}

function toolNameFromType(type: string): string {
  if (type === "web_search_call" || type === "web_search") return "web_search";
  if (type === "x_search_call" || type === "x_search") return "x_search";
  return type.replace(/_call$/, "");
}

function readIncompleteReason(payload: unknown): string {
  if (!isRecord(payload) || !isRecord(payload.incomplete_details)) return "";
  const reason = firstString(payload.incomplete_details.reason);
  return reason ? `The response was incomplete: ${reason}` : "";
}

function firstString(...values: unknown[]): string {
  for (const value of values) {
    if (typeof value === "string" && value.trim()) return value.trim();
  }
  return "";
}

function readContentText(content: unknown): string {
  if (typeof content === "string") return content.trim();
  if (!Array.isArray(content)) return "";
  return content.map((item) => {
    if (typeof item === "string") return item;
    if (!isRecord(item)) return "";
    return typeof item.text === "string" ? item.text : typeof item.content === "string" ? item.content : "";
  }).filter(Boolean).join("\n").trim();
}

function readImages(payload: unknown): ImageResult[] {
  if (!isRecord(payload) || !Array.isArray(payload.data)) return [];
  return payload.data.flatMap((item) => {
    if (!isRecord(item)) return [];
    const url = typeof item.url === "string" && item.url.trim()
      ? item.url
      : typeof item.b64_json === "string" && item.b64_json.trim()
        ? `data:image/png;base64,${item.b64_json}`
        : "";
    return url ? [{ url, revisedPrompt: typeof item.revised_prompt === "string" ? item.revised_prompt : undefined }] : [];
  });
}

function readVideoStatus(payload: unknown): VideoStatus {
  if (!isRecord(payload) || !isVideoStatus(payload.status)) {
    throw new CreativeApiError(200, "The video status response was invalid", "invalid_response");
  }
  const result: VideoStatus = {
    status: payload.status,
    model: typeof payload.model === "string" ? payload.model : undefined,
    progress: typeof payload.progress === "number" && Number.isFinite(payload.progress)
      ? Math.max(0, Math.min(100, payload.progress))
      : payload.status === "done" ? 100 : 0,
  };
  if (isRecord(payload.video) && typeof payload.video.url === "string") {
    result.video = {
      url: payload.video.url,
      duration: typeof payload.video.duration === "number" ? payload.video.duration : undefined,
      respectModeration: typeof payload.video.respect_moderation === "boolean" ? payload.video.respect_moderation : undefined,
    };
  }
  if (isRecord(payload.error) && typeof payload.error.message === "string") {
    result.error = {
      code: typeof payload.error.code === "string" ? payload.error.code : undefined,
      message: payload.error.message,
    };
  }
  return result;
}

function readError(payload: unknown): { code?: string; message?: string } {
  if (!isRecord(payload)) return {};
  const error = isRecord(payload.error) ? payload.error : payload;
  return {
    code: typeof error.code === "string" ? error.code : undefined,
    message: typeof error.message === "string" ? error.message : undefined,
  };
}

function parseJSON(value: string): unknown {
  if (!value.trim()) return null;
  try {
    return JSON.parse(value);
  } catch {
    return null;
  }
}

function isVideoStatus(value: unknown): value is VideoStatus["status"] {
  return value === "pending" || value === "done" || value === "failed";
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}
