import { useRef, useState, type FormEvent } from "react";
import { useMutation } from "@tanstack/react-query";
import { ArrowUp, ExternalLink, ImageUpscale, Images, Loader2, RefreshCw, TvMinimal, Upload, X } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { editImage, readImageAsDataURI, resolveEditImageURL, type ImageResult } from "@/features/creative-console/creative-console-api";
import { composerClassName, imageAspectRatios, imageResolutions, type CreativePanelProps, CompactModelSelect, CompactSelect, LoadingResult, WelcomeState } from "@/features/creative-console/shared";


type SourceState = { value: string; label: string; seq: number };

// ImageEditPanel 负责图编（POST /v1/images/edits）。
// 底图有四个来源：图片页的返工交接、本面板结果的再返工、本地文件、手填地址。
// 同源地址在提交前读成 data:image/...;base64 内联，由网关服务端解码后转存上游，
// 因此本机生成的图片不需要具备公网地址就能返工。
export function ImageEditPanel({ apiKey, model, modelOptions, onModelChange, reworkSource }: CreativePanelProps) {
  const { t } = useTranslation();
  const [prompt, setPrompt] = useState("");
  const [source, setSource] = useState<SourceState | null>(null);
  const [sourceLoading, setSourceLoading] = useState(false);
  const [count, setCount] = useState("1");
  const [aspectRatio, setAspectRatio] = useState("1:1");
  const [resolution, setResolution] = useState("1k");
  const [quality, setQuality] = useState<"low" | "medium">("medium");
  const [images, setImages] = useState<ImageResult[]>([]);
  const [sourceError, setSourceError] = useState("");
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const supportsQuality = model.toLowerCase().endsWith("grok-imagine-image-2.0");

  // seq 更大代表更晚的一次交接：图片页返工过的新图要盖掉本面板上一次选的底图。
  const rework = reworkSource && (!source || reworkSource.seq > source.seq)
    ? { value: reworkSource.url, label: t("creativeConsole.imageEditInlineRework"), seq: reworkSource.seq }
    : null;
  const activeSource = rework ?? source;
  const sourceURL = activeSource?.value ?? "";
  const inlineSource = sourceURL.startsWith("data:");

  const mutation = useMutation({
    mutationFn: async (request: { apiKey: string; model: string; prompt: string; count: number; aspectRatio: string; resolution: string; quality?: "low" | "medium" }) => {
      const imageURL = await resolveEditImageURL(sourceURL);
      return editImage({ ...request, imageURL });
    },
    onSuccess: setImages,
  });

  async function applySource(item: string | Blob, label: string): Promise<void> {
    setSourceLoading(true);
    setSourceError("");
    try {
      const value = typeof item === "string" && item.startsWith("data:") ? item : await readImageAsDataURI(item);
      setSource({ value, label, seq: reworkSource?.seq ?? 0 });
    } catch (error) {
      setSourceError(error instanceof Error ? error.message : t("creativeConsole.errors.inlineSourceFailed"));
    } finally {
      setSourceLoading(false);
    }
  }

  function clearSource(): void {
    setSource({ value: "", label: "", seq: reworkSource?.seq ?? 0 });
    setSourceError("");
  }

  function submit(event: FormEvent): void {
    event.preventDefault();
    if (!apiKey || !model || !prompt.trim() || !sourceURL.trim() || sourceLoading || mutation.isPending) return;
    mutation.reset();
    mutation.mutate({
      apiKey, model, prompt: prompt.trim(),
      count: Number(count), aspectRatio, resolution, quality: supportsQuality ? quality : undefined,
    });
  }

  return (
    <div className="flex h-full min-h-0 flex-col overflow-hidden">
      <div className="min-h-0 flex-1 overflow-y-auto py-6">
        <div className="flex min-h-full w-full flex-col justify-center px-3 sm:px-6">
          {images.length === 0 && !mutation.isPending ? <WelcomeState title={t("creativeConsole.welcomeImageEdit")} /> : null}
          {mutation.isPending ? <LoadingResult text={t("creativeConsole.generatingImageEdit")} /> : null}
          {images.length > 0 ? (
            <div className="grid grid-cols-1 gap-4 md:grid-cols-2" aria-live="polite">
              {images.map((image, index) => (
                <figure key={`${image.url}-${index}`} className="group min-w-0 overflow-hidden">
                  <img src={image.url} alt={t("creativeConsole.generatedImageAlt", { index: index + 1 })} className="aspect-square w-full rounded-xl bg-muted object-contain" loading="lazy" />
                  <figcaption className="flex min-w-0 items-center justify-between gap-2 py-1.5">
                    <span className="truncate text-xs text-muted-foreground">{t("creativeConsole.imageNumber", { index: index + 1 })}</span>
                    <div className="flex shrink-0 items-center gap-1">
                      <Button type="button" variant="ghost" size="sm" className="h-7 gap-1.5 px-2 text-[11px]" disabled={sourceLoading} onClick={() => void applySource(image.url, t("creativeConsole.imageEditInlineRework"))}>
                        <RefreshCw className="size-3.5" />{t("creativeConsole.rework")}
                      </Button>
                      <Button variant="ghost" size="icon" asChild><a href={image.url} target="_blank" rel="noreferrer" aria-label={t("creativeConsole.open")}><ExternalLink /></a></Button>
                    </div>
                  </figcaption>
                </figure>
              ))}
            </div>
          ) : null}
          {mutation.isError ? <div className="mt-3 px-2 text-[11px] text-destructive">{mutation.error.message}</div> : null}
        </div>
      </div>

      <form className="w-full shrink-0 px-3 pb-2 sm:px-6 sm:pb-3" onSubmit={submit}>
        <div className={composerClassName}>
          <div className="flex items-center gap-2 border-b border-border/50 px-3 py-2">
            <input
              ref={fileInputRef}
              type="file"
              accept="image/*"
              className="hidden"
              onChange={(event) => {
                const file = event.target.files?.[0];
                event.target.value = "";
                if (file) void applySource(file, file.name);
              }}
            />
            <Button type="button" variant="secondary" size="sm" className="h-8 shrink-0 gap-1.5" disabled={!apiKey || sourceLoading} onClick={() => fileInputRef.current?.click()}>
              {sourceLoading ? <Loader2 className="animate-spin" /> : <Upload />}
              {t("creativeConsole.imageEditUpload")}
            </Button>
            {activeSource ? (
              <div className="flex min-w-0 flex-1 items-center gap-2 rounded-md bg-secondary/60 py-1 pl-1 pr-1">
                {sourceURL ? <img src={sourceURL} alt="" className="size-8 shrink-0 rounded object-cover" /> : <span className="size-8 shrink-0 rounded bg-muted" />}
                <span className="min-w-0 flex-1 truncate text-[11px] text-muted-foreground" title={inlineSource ? activeSource.label : sourceURL}>
                  {activeSource.label || t("creativeConsole.imageEditSource")}
                </span>
                <Button type="button" size="icon" variant="ghost" className="size-6 shrink-0" aria-label={t("creativeConsole.clearSourceImage")} onClick={clearSource}><X /></Button>
              </div>
            ) : (
              <Input
                id="image-edit-source"
                type="url"
                value=""
                onChange={(event) => { setSourceError(""); setSource({ value: event.target.value, label: event.target.value, seq: reworkSource?.seq ?? 0 }); }}
                placeholder={t("creativeConsole.imageEditSourcePlaceholder")}
                aria-label={t("creativeConsole.imageEditSource")}
                className="h-8 min-w-0 flex-1 border-0 bg-transparent px-1 font-mono text-xs shadow-none"
              />
            )}
          </div>
          <Textarea id="image-edit-prompt" value={prompt} onChange={(event) => setPrompt(event.target.value)} placeholder={t("creativeConsole.imageEditPlaceholder")} className="min-h-24 resize-none border-0 bg-transparent px-4 py-3 text-sm focus-visible:ring-0" />
          <div className="flex flex-wrap items-center justify-between gap-2 px-3 pb-3">
            <div className="flex min-w-0 flex-wrap items-center gap-1">
              <CompactModelSelect value={model} models={modelOptions} onChange={onModelChange} />
              <CompactSelect value={count} options={["1", "2", "3", "4"]} onChange={setCount} ariaLabel={t("creativeConsole.count")} suffix="×" icon={<Images />} />
              <CompactSelect value={aspectRatio} options={imageAspectRatios} onChange={setAspectRatio} ariaLabel={t("creativeConsole.aspectRatio")} icon={<TvMinimal />} />
              <CompactSelect value={resolution} options={imageResolutions} onChange={setResolution} ariaLabel={t("creativeConsole.resolution")} icon={<ImageUpscale />} />
              {supportsQuality ? <CompactSelect value={quality} options={["low", "medium"]} onChange={(value) => setQuality(value as "low" | "medium")} ariaLabel={t("creativeConsole.quality")} /> : null}
            </div>
            <Button type="submit" size="icon" aria-label={t("creativeConsole.editImage")} disabled={!apiKey || !model || !prompt.trim() || !sourceURL.trim() || sourceLoading || mutation.isPending}>{mutation.isPending ? <Loader2 className="animate-spin" /> : <ArrowUp />}</Button>
          </div>
        </div>
        {sourceError ? <div className="mt-1 px-2 text-[11px] text-destructive">{sourceError}</div> : null}
      </form>
    </div>
  );
}
