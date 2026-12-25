import type { ReactNode } from "react";
import { RefreshCw } from "lucide-react";
import { useTranslation } from "react-i18next";

import { Button } from "@/components/ui/button";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Spinner } from "@/components/ui/spinner";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import type { ClientModel } from "@/features/creative-console/creative-console-api";
import { cn } from "@/shared/lib/cn";

export type CreativeMode = "chat" | "image";

/** 图片页交给图编页的底图。seq 自增用于对同一张图重复触发装载。 */
export type CreativeReworkSource = { url: string; seq: number };

export type CreativePanelProps = {
  apiKey: string;
  model: string;
  modelOptions: ClientModel[];
  onModelChange: (model: string) => void;
  reworkSource?: CreativeReworkSource;
  onRework?: (imageURL: string) => void;
};

export const imageAspectRatios = ["1:1", "16:9", "9:16", "4:3", "3:4", "3:2", "2:3"] as const;
export const videoAspectRatios = ["1:1", "16:9", "9:16", "4:3", "3:4", "3:2", "2:3"] as const;
export const imageResolutions = ["1k", "2k"] as const;
export const videoResolutions = ["480p", "720p", "1080p"] as const;
export const composerClassName = "overflow-hidden rounded-sm border-2 border-dashed border-[#2c2c2c] bg-[#fffef5] shadow-[4px_4px_0px_#4ecdc4] transition-all focus-within:shadow-[4px_4px_0px_#ffd93d] rotate-[-0.2deg]";

let fallbackMessageID = 0;

export function createCreativeMessageId(): string {
  if (typeof globalThis.crypto?.randomUUID === "function") return globalThis.crypto.randomUUID();
  fallbackMessageID += 1;
  return `creative-${Date.now().toString(36)}-${fallbackMessageID.toString(36)}`;
}

export function createCreativeCacheKey(): string {
  return `creative-console-${createCreativeMessageId()}`;
}

export function currentTimestamp(): number {
  return Date.now();
}

export function validDuration(value: string): boolean {
  const duration = Number(value);
  return Number.isInteger(duration) && duration >= 1 && duration <= 15;
}

export function WelcomeState({ title }: { title: string }) {
  return (
    <div className="flex min-h-[20rem] items-center justify-center px-6 text-center">
      <h2 className="max-w-2xl text-xl font-bold tracking-tight text-[#2c2c2c] sm:text-2xl font-sans rotate-[-0.5deg] border-2 border-dashed border-[#2c2c2c] bg-[#ffd93d]/30 px-6 py-4 rounded-sm shadow-[3px_3px_0px_#4ecdc4]">{title}</h2>
    </div>
  );
}

export function LoadingResult({ text }: { text: string }) {
  return (
    <div className="flex min-h-[20rem] items-center justify-center gap-3 text-xs text-[#2c2c2c] font-sans">
      <div className="flex items-center gap-2 rounded-sm border-2 border-dashed border-[#2c2c2c] bg-[#ffd93d] px-4 py-2 shadow-[3px_3px_0px_#2c2c2c] font-bold">
        <Spinner className="size-4" />{text}
      </div>
    </div>
  );
}

export function InlineError({ message }: { message: string }) {
  return (
    <div role="alert" className="rounded-sm border-2 border-dashed border-[#ff6b6b] bg-[#ff6b6b]/10 px-3 py-2 text-xs font-sans leading-5 text-[#ff6b6b] shadow-[2px_2px_0px_#2c2c2c]">
      {message}
    </div>
  );
}

export function RetryableError({ message, onRetry }: { message: string; onRetry: () => void }) {
  const { t } = useTranslation();
  return (
    <div role="alert" className="flex flex-col gap-2 rounded-sm border-2 border-dashed border-[#ff6b6b] bg-[#ff6b6b]/10 px-3 py-2 text-xs font-sans leading-5 text-[#ff6b6b] shadow-[2px_2px_0px_#2c2c2c] sm:flex-row sm:items-center sm:justify-between">
      <span>{message}</span>
      <Button type="button" variant="destructive" size="sm" className="self-start sm:self-auto" onClick={onRetry}>
        <RefreshCw />{t("common.retry")}
      </Button>
    </div>
  );
}

export function MetaItem({ label, value }: { label: string; value: string; mono?: boolean }) {
  return <div className="min-w-0 py-2"><div className="mb-1 text-[11px] text-[#666666] font-sans">{label}</div><div className="truncate text-xs text-[#2c2c2c] font-sans" title={value}>{value}</div></div>;
}

export function CompactModelSelect({ value, models, onChange }: { value: string; models: ClientModel[]; onChange: (model: string) => void }) {
  const { t } = useTranslation();
  return (
    <Select value={value} onValueChange={onChange} disabled={models.length === 0}>
      <SelectTrigger className="h-8 w-auto max-w-56 gap-1 rounded-sm border-2 border-dashed border-[#2c2c2c] bg-[#fffef5] px-2 text-xs font-sans text-[#2c2c2c] shadow-[2px_2px_0px_#4ecdc4] hover:bg-[#f8f7f0] focus:ring-0" aria-label={t("creativeConsole.model")}>
        <SelectValue placeholder={models.length === 0 ? t("creativeConsole.noModels") : t("creativeConsole.selectModel")} />
      </SelectTrigger>
      <SelectContent className="rounded-sm border-2 border-dashed border-[#2c2c2c] bg-[#fffef5] shadow-[4px_4px_0px_#4ecdc4]">{models.map((item) => <SelectItem key={item.id} value={item.id} className="rounded-sm font-sans">{item.label ?? item.id}</SelectItem>)}</SelectContent>
    </Select>
  );
}

export function CompactSelect({ value, options, onChange, ariaLabel, suffix, icon }: { value: string; options: readonly string[]; onChange: (value: string) => void; ariaLabel: string; suffix?: string; icon?: ReactNode }) {
  return (
    <Select value={value} onValueChange={onChange}>
      <SelectTrigger className="h-8 w-auto gap-1.5 rounded-sm border-2 border-dashed border-[#2c2c2c] bg-[#fffef5] px-2 text-xs font-sans text-[#2c2c2c] shadow-[2px_2px_0px_#ffd93d] hover:bg-[#f8f7f0] focus:ring-0 [&>svg]:size-3.5 [&>svg]:shrink-0" aria-label={ariaLabel}>
        {icon}
        <SelectValue>{value}{suffix}</SelectValue>
      </SelectTrigger>
      <SelectContent className="rounded-sm border-2 border-dashed border-[#2c2c2c] bg-[#fffef5] shadow-[4px_4px_0px_#4ecdc4]">{options.map((item) => <SelectItem key={item} value={item} className="rounded-sm font-sans">{item}{suffix}</SelectItem>)}</SelectContent>
    </Select>
  );
}

export function CompactIconSelect({ value, options, onChange, ariaLabel, icon, active = false, disabled = false }: { value: string; options: Array<{ value: string; label: string }>; onChange: (value: string) => void; ariaLabel: string; icon: ReactNode; active?: boolean; disabled?: boolean }) {
  const selectedLabel = options.find((option) => option.value === value)?.label ?? ariaLabel;
  return (
    <Select value={value} onValueChange={onChange} disabled={disabled}>
      <Tooltip>
        <TooltipTrigger asChild>
          <SelectTrigger className={cn("h-8 w-auto min-w-8 gap-1 rounded-sm border-2 border-dashed border-[#2c2c2c] bg-[#fffef5] px-2 shadow-[2px_2px_0px_#4ecdc4] hover:bg-[#f8f7f0] focus:ring-0", active && "bg-[#ffd93d] text-[#2c2c2c]")} aria-label={`${ariaLabel}: ${selectedLabel}`}>
            <span className="flex items-center [&_svg]:size-3.5">{icon}</span>
          </SelectTrigger>
        </TooltipTrigger>
        <TooltipContent>{ariaLabel} · {selectedLabel}</TooltipContent>
      </Tooltip>
      <SelectContent className="rounded-sm border-2 border-dashed border-[#2c2c2c] bg-[#fffef5] shadow-[4px_4px_0px_#4ecdc4]">{options.map((option) => <SelectItem key={option.value} value={option.value} className="rounded-sm font-sans">{option.label}</SelectItem>)}</SelectContent>
    </Select>
  );
}

export function XSocialIcon({ className }: { className?: string }) {
  return (
    <svg className={className} viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
      <path d="M18.244 2.25h3.308l-7.227 8.26 8.502 11.24H16.17l-5.214-6.817L4.99 21.75H1.68l7.73-8.835L1.254 2.25H8.08l4.713 6.231zm-1.161 17.52h1.833L7.084 4.126H5.117z" />
    </svg>
  );
}
