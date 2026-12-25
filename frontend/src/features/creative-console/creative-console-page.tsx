import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ImageIcon, KeyRound, MessageSquareText, X } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { ChatPanel } from "@/features/creative-console/chat-panel";
import { listClientModels, type ClientModel } from "@/features/creative-console/creative-console-api";
import { ImagePanel } from "@/features/creative-console/image-panel";
import { type CreativeMode, type CreativePanelProps, InlineError, RetryableError } from "@/features/creative-console/shared";
import { PageHeader } from "@/shared/components/page-header";
import { cn } from "@/shared/lib/cn";

// 客户端密钥自持：密钥只保存在使用者自己的浏览器里，创意工坊因此不需要管理员登录态。
const clientKeyStorageKey = "grok2api:studio:client-key";

function readStoredClientKey(): string {
  try {
    return (window.localStorage.getItem(clientKeyStorageKey) ?? "").trim();
  } catch {
    return "";
  }
}

function maskClientKey(value: string): string {
  if (value.length <= 10) return value;
  return `${value.slice(0, 6)}…${value.slice(-4)}`;
}

// 聊天记录等本地状态按密钥隔离，但不要把密钥明文写进 localStorage 的键名里，
// 因此用一段非可逆摘要作为作用域标识。
function clientKeyScope(value: string): string {
  let hash = 2166136261;
  for (let index = 0; index < value.length; index += 1) {
    hash ^= value.charCodeAt(index);
    hash = Math.imul(hash, 16777619);
  }
  return (hash >>> 0).toString(16);
}

export function CreativeConsolePage() {
  const { t } = useTranslation();
  const [mode, setMode] = useState<CreativeMode>("image");
  const [clientKey, setClientKey] = useState(readStoredClientKey);
  const [keyDraft, setKeyDraft] = useState("");
  const [keyEditing, setKeyEditing] = useState(false);
  const [selectedModels, setSelectedModels] = useState<Record<CreativeMode, string>>({ image: "", chat: "" });
  const [chatToolbarElement, setChatToolbarElement] = useState<HTMLDivElement | null>(null);

  const modelsQuery = useQuery({
    queryKey: ["creative-console", "client-models", clientKey],
    queryFn: ({ signal }) => listClientModels({ apiKey: clientKey, signal }),
    enabled: Boolean(clientKey),
    retry: false,
    staleTime: 60_000,
  });

  const modelGroups = useMemo(() => {
    const models = modelsQuery.data ?? [];
    const pick = (...capabilities: string[]): ClientModel[] =>
      models.filter((model) => capabilities.includes(model.capability));
    return {
      image: pick("image"),
      chat: pick("chat", "responses"),
    };
  }, [modelsQuery.data]);

  const effectiveModels = useMemo<Record<CreativeMode, string>>(() => {
    const resolve = (group: ClientModel[], selected: string): string =>
      group.some((model) => model.id === selected) ? selected : group[0]?.id ?? "";
    return {
      image: resolve(modelGroups.image, selectedModels.image),
      chat: resolve(modelGroups.chat, selectedModels.chat),
    };
  }, [modelGroups, selectedModels]);

  const apiKey = clientKey;
  const keyScope = apiKey ? clientKeyScope(apiKey) : "anonymous";

  function applyClientKey(): void {
    const next = keyDraft.trim();
    setClientKey(next);
    setKeyEditing(false);
    setKeyDraft("");
    try {
      if (next) window.localStorage.setItem(clientKeyStorageKey, next);
      else window.localStorage.removeItem(clientKeyStorageKey);
    } catch {
      // 隐私模式下 localStorage 不可用：密钥仅对本次会话有效。
    }
  }

  function clearClientKey(): void {
    setClientKey("");
    setKeyDraft("");
    setKeyEditing(true);
    try {
      window.localStorage.removeItem(clientKeyStorageKey);
    } catch {
      // 同上，忽略。
    }
  }

  function panelProps(panelMode: CreativeMode): CreativePanelProps {
    return {
      apiKey,
      model: effectiveModels[panelMode],
      modelOptions: modelGroups[panelMode],
      onModelChange: (model) => setSelectedModels((current) => ({ ...current, [panelMode]: model })),
    };
  }

  const showKeyForm = keyEditing || !apiKey;

  return (
    <div className="flex h-[calc(100dvh-5rem)] min-h-[36rem] flex-col gap-5 overflow-hidden font-sans">
      <PageHeader title={t("creativeConsole.title")} description={t("creativeConsole.description")} />

      <section className="flex min-h-0 flex-1 flex-col overflow-hidden">
        <div className="flex min-h-9 shrink-0 flex-col gap-3 lg:flex-row lg:items-center lg:justify-between">
          <Tabs value={mode} onValueChange={(value) => setMode(value as CreativeMode)}>
            <TabsList className="h-9 w-full rounded-sm border-2 border-dashed border-[#2c2c2c] bg-[#f8f7f0] p-1 shadow-[3px_3px_0px_#4ecdc4] lg:w-auto">
              <TabsTrigger className="flex-1 gap-1.5 rounded-sm px-3 lg:min-w-20 [&_svg]:size-3.5" value="image"><ImageIcon />{t("creativeConsole.modes.image")}</TabsTrigger>
              <TabsTrigger className="flex-1 gap-1.5 rounded-sm px-3 lg:min-w-20 [&_svg]:size-3.5" value="chat"><MessageSquareText />{t("creativeConsole.modes.chat")}</TabsTrigger>
            </TabsList>
          </Tabs>

          <div className="flex min-w-0 items-center gap-2">
            {showKeyForm ? (
              <div className="flex min-w-0 flex-1 items-center gap-1.5 lg:w-96 lg:flex-none">
                <Input
                  id="creative-key"
                  type="password"
                  autoComplete="off"
                  value={keyDraft}
                  onChange={(event) => setKeyDraft(event.target.value)}
                  onKeyDown={(event) => {
                    if (event.key !== "Enter") return;
                    event.preventDefault();
                    applyClientKey();
                  }}
                  placeholder={t("creativeConsole.keyPlaceholder")}
                  aria-label={t("creativeConsole.clientKey")}
                  className="min-w-0 flex-1 bg-[#fffef5] font-sans text-xs"
                />
                <Button type="button" size="sm" className="shrink-0" disabled={!keyDraft.trim()} onClick={applyClientKey}>{t("creativeConsole.useKey")}</Button>
                {apiKey ? <Button type="button" size="icon" variant="ghost" className="shrink-0" aria-label={t("creativeConsole.cancelKeyEdit")} onClick={() => { setKeyEditing(false); setKeyDraft(""); }}><X /></Button> : null}
              </div>
            ) : (
              <div className="flex min-w-0 items-center gap-1.5 rounded-sm border-2 border-dashed border-[#2c2c2c] bg-[#ffd93d]/20 py-1 pl-2.5 pr-1 shadow-[2px_2px_0px_#2c2c2c] rotate-[0.3deg]">
                <KeyRound className="size-3.5 shrink-0 text-[#2c2c2c]" />
                <span className="min-w-0 flex-1 truncate font-sans text-xs font-bold text-[#2c2c2c]" title={t("creativeConsole.clientKeyStored")}>{maskClientKey(apiKey)}</span>
                <Button type="button" size="sm" variant="ghost" className="h-6 shrink-0 px-2 text-[11px]" onClick={() => { setKeyDraft(""); setKeyEditing(true); }}>{t("creativeConsole.changeKey")}</Button>
                <Button type="button" size="icon" variant="ghost" className="size-6 shrink-0" aria-label={t("creativeConsole.clearKey")} onClick={clearClientKey}><X /></Button>
              </div>
            )}
            <div ref={setChatToolbarElement} className={cn("items-center gap-1", mode === "chat" ? "flex" : "hidden")} />
          </div>
        </div>

        <div className="shrink-0 space-y-2 px-3 pt-2">
          {!apiKey ? <InlineError message={t("creativeConsole.errors.noKey")} /> : null}
          {modelsQuery.isError ? <RetryableError message={modelsQuery.error.message} onRetry={() => void modelsQuery.refetch()} /> : null}
        </div>

        <div className="min-h-0 flex-1">
          <div className="h-full" hidden={mode !== "image"}><ImagePanel {...panelProps("image")} /></div>
          <div className="h-full" hidden={mode !== "chat"}><ChatPanel key={keyScope} storageScope={keyScope} toolbarElement={chatToolbarElement} {...panelProps("chat")} /></div>
        </div>
      </section>
    </div>
  );
}
