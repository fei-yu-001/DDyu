import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Bot, ClipboardPaste, FileUp, ListChecks, ScrollText, Square, TriangleAlert, UserPlus } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Textarea } from "@/components/ui/textarea";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import {
  fetchAccountFactoryStatus,
  importLedgerAccounts,
  importWebAccounts,
  startAccountFactoryRegister,
  stopAccountFactoryRegister,
  type AccountFactoryImportResultDTO,
  type AccountImportResultDTO,
  type AccountTaskProgressDTO,
} from "@/features/accounts/accounts-api";
import { buildSsoImportFile, parseSsoBatchText } from "@/features/accounts/sso-batch-import";
import { ApiError } from "@/shared/api/client";
import { formatDateTime } from "@/shared/lib/format";
import { PageHeader } from "@/shared/components/page-header";

const previewLimit = 50;

// 账号补充：把注册工具导出的批量账号文本（email----password----sso 或纯 SSO token）
// 粘贴或上传后，统一转成 Grok Web 凭据 JSON 走既有导入接口，无需再跑命令行脚本。
// 顶部的一键卡片则直接拉起 tools/grok-bytao 注册机，注册结束自动把账本新账号入库。
export function AccountImportPage() {
  const { t, i18n } = useTranslation();
  const queryClient = useQueryClient();
  const [rawText, setRawText] = useState("");
  const [progress, setProgress] = useState<AccountTaskProgressDTO | null>(null);
  const [result, setResult] = useState<AccountImportResultDTO | null>(null);
  const [registerCount, setRegisterCount] = useState(1);
  const [ledgerImport, setLedgerImport] = useState<AccountFactoryImportResultDTO | null>(null);
  const fileInputRef = useRef<HTMLInputElement>(null);
  const abortRef = useRef<AbortController | null>(null);
  const autoImportRef = useRef(false);

  const parsed = useMemo(() => parseSsoBatchText(rawText), [rawText]);

  const factoryQuery = useQuery({
    queryKey: ["account-factory-status"],
    queryFn: fetchAccountFactoryStatus,
    refetchInterval: (query) => (query.state.data?.running ? 2000 : false),
  });
  const factory = factoryQuery.data;
  const factoryRunning = factory?.running ?? false;
  const factoryStarted = Boolean(factory && factory.exitCode !== -1);

  useEffect(() => () => abortRef.current?.abort(), []);

  const ledgerImportMutation = useMutation({
    mutationFn: importLedgerAccounts,
    onSuccess: (value) => {
      setLedgerImport(value);
      void queryClient.invalidateQueries({ queryKey: ["account-factory-status"] });
      if (value.missingRows === 0) {
        toast.success(t("accounts.accountImport.factoryLedgerSynced"));
        return;
      }
      toast.success(t("accounts.accountImport.factoryImportCompleted", value));
    },
    onError: (error) => toast.error(error instanceof ApiError ? error.message : t("errors.generic")),
  });

  // 注册进程正常退出后自动把账本新账号导入号池；手动停止（非 0 退出）不自动导入。
  useEffect(() => {
    if (!factory) return;
    if (!factory.running && factory.exitCode === 0 && !autoImportRef.current) {
      autoImportRef.current = true;
      ledgerImportMutation.mutate();
    }
    if (factory.running) autoImportRef.current = false;
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [factory?.running, factory?.exitCode]);

  const startMutation = useMutation({
    mutationFn: (count: number) => startAccountFactoryRegister(count),
    onSuccess: () => {
      setLedgerImport(null);
      autoImportRef.current = false;
      toast.success(t("accounts.accountImport.factoryStarted"));
      void factoryQuery.refetch();
    },
    onError: (error) => toast.error(error instanceof ApiError ? error.message : t("errors.generic")),
  });

  const stopMutation = useMutation({
    mutationFn: stopAccountFactoryRegister,
    onSuccess: () => {
      toast.success(t("accounts.accountImport.factoryStopped"));
      void factoryQuery.refetch();
    },
    onError: (error) => toast.error(error instanceof ApiError ? error.message : t("errors.generic")),
  });

  const importMutation = useMutation({
    mutationFn: (file: File) => {
      const controller = new AbortController();
      abortRef.current = controller;
      setProgress(null);
      setResult(null);
      return importWebAccounts([file], setProgress, controller.signal);
    },
    onSuccess: (value) => {
      setResult(value);
      setRawText("");
      if (value.failed > 0) {
        toast.warning(t("accounts.accountImport.completedWithFailures", value));
        return;
      }
      toast.success(t("accounts.accountImport.completed", value));
    },
    onError: (error) => {
      if (error instanceof ApiError) {
        toast.error(error.message);
        return;
      }
      toast.error(t("errors.generic"));
    },
    onSettled: () => {
      abortRef.current = null;
    },
  });

  function loadFile(file: File | undefined): void {
    if (!file) return;
    if (file.size > 30 * 1024 * 1024) {
      toast.error(t("apiErrors.accountImportFileTooLarge"));
      return;
    }
    void file.text().then(setRawText).catch(() => toast.error(t("errors.generic")));
    if (fileInputRef.current) fileInputRef.current.value = "";
  }

  function startImport(): void {
    if (rawText.trim()) importMutation.mutate(buildSsoImportFile(parsed, rawText));
  }

  const importing = importMutation.isPending;
  const progressPercent = progress && progress.total > 0 ? Math.min(100, Math.round((progress.completed / progress.total) * 100)) : null;

  return (
    <div className="space-y-6">
      <PageHeader
        title={t("accounts.accountImport.title")}
        description={t("accounts.accountImport.description")}
      />

      <section className="space-y-3 rounded-lg border bg-card" aria-labelledby="account-factory-title">
        <div className="flex flex-col gap-2 border-b px-4 py-4 sm:flex-row sm:items-center sm:justify-between sm:px-5">
          <div className="min-w-0">
            <h2 id="account-factory-title" className="flex items-center gap-2 text-sm font-medium">
              <Bot className="size-4 text-muted-foreground" />
              {t("accounts.accountImport.factoryTitle")}
              {factoryRunning ? <Badge className="animate-pulse">{t("accounts.accountImport.factoryRunning")}</Badge> : null}
            </h2>
            <p className="mt-1 text-xs text-muted-foreground">{t("accounts.accountImport.factoryDescription")}</p>
          </div>
          <div className="flex shrink-0 flex-wrap items-center gap-2">
            <label className="flex items-center gap-2 text-xs text-muted-foreground" htmlFor="factory-count">
              {t("accounts.accountImport.factoryCount")}
              <Input
                id="factory-count"
                type="number"
                min={1}
                max={50}
                value={registerCount}
                onChange={(event) => setRegisterCount(Math.max(1, Math.min(50, Number(event.target.value) || 1)))}
                className="h-8 w-20"
                disabled={factoryRunning}
              />
            </label>
            {factoryRunning ? (
              <Button type="button" variant="destructive" size="sm" disabled={stopMutation.isPending} onClick={() => stopMutation.mutate()}>
                <Square />
                {t("accounts.accountImport.factoryStop")}
              </Button>
            ) : (
              <Button type="button" size="sm" disabled={startMutation.isPending} onClick={() => startMutation.mutate(registerCount)}>
                {startMutation.isPending ? <Spinner className="size-3.5" /> : <Bot />}
                {t("accounts.accountImport.factoryStart")}
              </Button>
            )}
          </div>
        </div>
        <div className="space-y-3 px-4 pb-4 sm:px-5 sm:pb-5">
          {factoryStarted && !factoryRunning && factory?.exitCode !== 0 ? (
            <p className="flex items-center gap-1.5 text-xs text-destructive">
              <TriangleAlert className="size-3.5" />
              {t("accounts.accountImport.factoryExitAbnormal", { code: factory?.exitCode, error: factory?.exitError ?? "" })}
            </p>
          ) : null}
          {ledgerImportMutation.isPending ? (
            <p className="flex items-center gap-2 text-xs text-muted-foreground">
              <Spinner className="size-3.5" />
              {t("accounts.accountImport.factoryImporting")}
            </p>
          ) : null}
          {ledgerImport ? (
            ledgerImport.missingRows === 0 ? (
              <p className="text-xs text-muted-foreground">{t("accounts.accountImport.factoryLedgerSyncedDetail", { parsedRows: ledgerImport.parsedRows, invalidRows: ledgerImport.invalidRows })}</p>
            ) : (
              <div className="flex flex-wrap items-center gap-2">
                <Badge>{t("accounts.accountImport.factoryResultCreated", { count: ledgerImport.created ?? 0 })}</Badge>
                <Badge variant="secondary">{t("accounts.accountImport.factoryResultSynced", { count: ledgerImport.synced ?? 0 })}</Badge>
                {(ledgerImport.failed ?? 0) > 0 ? <Badge variant="outline" className="text-destructive">{t("accounts.accountImport.resultFailed", { count: ledgerImport.failed })}</Badge> : null}
                {(ledgerImport.syncFailed ?? 0) > 0 ? <Badge variant="outline" className="text-destructive">{t("accounts.accountImport.resultSyncFailed", { count: ledgerImport.syncFailed })}</Badge> : null}
                <span className="text-xs text-muted-foreground">{t("accounts.accountImport.factoryResultDetail", { parsedRows: ledgerImport.parsedRows, invalidRows: ledgerImport.invalidRows, missingRows: ledgerImport.missingRows })}</span>
              </div>
            )
          ) : null}
          {factory && (factory.logTail || factoryRunning) ? (
            <div className="space-y-1.5">
              <p className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground"><ScrollText className="size-3.5" />{t("accounts.accountImport.factoryLog")}</p>
              <pre className="max-h-48 overflow-auto whitespace-pre-wrap rounded-md bg-secondary/50 p-3 font-mono text-[11px] leading-4 text-muted-foreground">{factory.logTail || t("accounts.accountImport.factoryLogWaiting")}</pre>
              {factory.startedAt && new Date(factory.startedAt).getTime() > 0 ? (
                <p className="text-xs text-muted-foreground">{t("accounts.accountImport.factoryStartedAt", { time: formatDateTime(factory.startedAt, i18n.language) })} · {t("accounts.accountImport.factoryLedgerRows", { count: factory.ledgerRows })}</p>
              ) : (
                <p className="text-xs text-muted-foreground">{t("accounts.accountImport.factoryLedgerRows", { count: factory.ledgerRows })}</p>
              )}
            </div>
          ) : null}
          <div className="flex flex-wrap items-center gap-2">
            <Button type="button" variant="secondary" size="sm" disabled={factoryRunning || ledgerImportMutation.isPending} onClick={() => ledgerImportMutation.mutate()}>
              <UserPlus />
              {t("accounts.accountImport.factoryImportNow")}
            </Button>
            <span className="text-xs text-muted-foreground">{t("accounts.accountImport.factoryImportNowHelp")}</span>
          </div>
        </div>
      </section>

      <section className="space-y-3 rounded-lg border bg-card" aria-labelledby="account-import-input-title">
        <div className="flex flex-col gap-2 border-b px-4 py-4 sm:flex-row sm:items-center sm:justify-between sm:px-5">
          <div className="min-w-0">
            <h2 id="account-import-input-title" className="flex items-center gap-2 text-sm font-medium">
              <ClipboardPaste className="size-4 text-muted-foreground" />
              {t("accounts.accountImport.inputTitle")}
            </h2>
            <p className="mt-1 text-xs text-muted-foreground">{t("accounts.accountImport.inputHelp")}</p>
          </div>
          <Button type="button" variant="secondary" size="sm" disabled={importing} onClick={() => fileInputRef.current?.click()}>
            <FileUp />
            {t("accounts.accountImport.uploadFile")}
          </Button>
          <input
            ref={fileInputRef}
            type="file"
            accept=".txt,.json,.csv,text/plain,application/json"
            className="hidden"
            onChange={(event) => loadFile(event.target.files?.[0])}
          />
        </div>
        <div className="px-4 pb-4 sm:px-5 sm:pb-5">
          <Textarea
            value={rawText}
            onChange={(event) => setRawText(event.target.value)}
            rows={10}
            spellCheck={false}
            className="min-h-48 resize-y font-mono text-xs"
            placeholder={t("accounts.accountImport.placeholder")}
          />
        </div>
      </section>

      {rawText.trim() ? (
        <section className="space-y-3 rounded-lg border bg-card" aria-labelledby="account-import-preview-title">
          <div className="flex flex-col gap-2 border-b px-4 py-4 sm:flex-row sm:items-center sm:justify-between sm:px-5">
            <div className="min-w-0">
              <h2 id="account-import-preview-title" className="flex items-center gap-2 text-sm font-medium">
                <ListChecks className="size-4 text-muted-foreground" />
                {t("accounts.accountImport.previewTitle")}
              </h2>
              <p className="mt-1 text-xs text-muted-foreground">{t("accounts.accountImport.previewHelp")}</p>
            </div>
          </div>
          <div className="space-y-4 px-4 pb-4 sm:px-5 sm:pb-5">
            {parsed.jsonPassthrough ? (
              <p className="rounded-md bg-secondary/50 px-3 py-2 text-xs text-muted-foreground">{t("accounts.accountImport.jsonPassthrough")}</p>
            ) : (
              <>
                <div className="flex flex-wrap items-center gap-2">
                  <Badge variant="secondary">{t("accounts.accountImport.recognized", { count: parsed.entries.length })}</Badge>
                  {parsed.duplicates > 0 ? <Badge variant="outline">{t("accounts.accountImport.duplicates", { count: parsed.duplicates })}</Badge> : null}
                  {parsed.invalidLines.length > 0 ? (
                    <Tooltip>
                      <TooltipTrigger asChild>
                        <Badge variant="outline" className="text-destructive"><TriangleAlert className="mr-1 size-3" />{t("accounts.accountImport.invalid", { count: parsed.invalidLines.length })}</Badge>
                      </TooltipTrigger>
                      <TooltipContent>{t("accounts.accountImport.invalidLines", { lines: parsed.invalidLines.slice(0, 20).join(", ") })}</TooltipContent>
                    </Tooltip>
                  ) : null}
                </div>
                {parsed.entries.length > 0 ? (
                  <div className="overflow-hidden rounded-md border">
                    <Table>
                      <TableHeader>
                        <TableRow>
                          <TableHead className="w-8">#</TableHead>
                          <TableHead>{t("accounts.name")}</TableHead>
                          <TableHead>{t("accounts.accountImport.tokenColumn")}</TableHead>
                        </TableRow>
                      </TableHeader>
                      <TableBody>
                        {parsed.entries.slice(0, previewLimit).map((entry, index) => (
                          <TableRow key={`${entry.token}-${index}`}>
                            <TableCell className="text-muted-foreground">{index + 1}</TableCell>
                            <TableCell className="max-w-72 truncate">{entry.name || t("accounts.accountImport.unnamed")}</TableCell>
                            <TableCell className="max-w-40 truncate font-mono text-xs text-muted-foreground" title={entry.token}>{entry.token}</TableCell>
                          </TableRow>
                        ))}
                      </TableBody>
                    </Table>
                  </div>
                ) : null}
                {parsed.entries.length > previewLimit ? (
                  <p className="text-xs text-muted-foreground">{t("accounts.accountImport.previewTruncated", { shown: previewLimit, total: parsed.entries.length })}</p>
                ) : null}
              </>
            )}
          </div>
        </section>
      ) : null}

      <section className="space-y-3 rounded-lg border bg-card" aria-labelledby="account-import-action-title">
        <div className="flex flex-col gap-2 border-b px-4 py-4 sm:flex-row sm:items-center sm:justify-between sm:px-5">
          <div className="min-w-0">
            <h2 id="account-import-action-title" className="flex items-center gap-2 text-sm font-medium">
              <UserPlus className="size-4 text-muted-foreground" />
              {t("accounts.accountImport.actionTitle")}
            </h2>
            <p className="mt-1 text-xs text-muted-foreground">{t("accounts.accountImport.actionHelp")}</p>
          </div>
          <Button
            type="button"
            size="sm"
            disabled={importing || rawText.trim() === ""}
            onClick={startImport}
          >
            {importing ? <Spinner className="size-3.5" /> : <UserPlus />}
            {importing ? t("common.loading") : t("accounts.accountImport.start", { count: parsed.jsonPassthrough ? 0 : parsed.entries.length })}
          </Button>
        </div>
        <div className="space-y-3 px-4 pb-4 sm:px-5 sm:pb-5">
          {importing && progress ? (
            <div className="space-y-1.5">
              <div className="h-1.5 overflow-hidden rounded-full bg-secondary">
                <div
                  className="h-full rounded-full bg-primary transition-all"
                  style={{ width: `${progressPercent ?? 5}%` }}
                />
              </div>
              <p className="text-xs text-muted-foreground">
                {t(progress.phase === "syncing" ? "common.syncingProgress" : "common.importingProgress", { completed: progress.completed, total: progress.total })}
              </p>
            </div>
          ) : null}
          {result ? (
            <div className="flex flex-wrap items-center gap-2">
              <Badge>{t("accounts.accountImport.resultCreated", { count: result.created })}</Badge>
              {result.updated > 0 ? <Badge variant="secondary">{t("accounts.accountImport.resultUpdated", { count: result.updated })}</Badge> : null}
              {result.skipped > 0 ? <Badge variant="outline">{t("accounts.accountImport.resultSkipped", { count: result.skipped })}</Badge> : null}
              {result.failed > 0 ? <Badge variant="outline" className="text-destructive">{t("accounts.accountImport.resultFailed", { count: result.failed })}</Badge> : null}
              {result.synced > 0 ? <Badge variant="secondary">{t("accounts.accountImport.resultSynced", { count: result.synced })}</Badge> : null}
              {result.syncFailed > 0 ? <Badge variant="outline" className="text-destructive">{t("accounts.accountImport.resultSyncFailed", { count: result.syncFailed })}</Badge> : null}
            </div>
          ) : null}
          {!importing && !result ? (
            <p className="text-xs text-muted-foreground">{t("accounts.accountImport.idleHint")}</p>
          ) : null}
        </div>
      </section>
    </div>
  );
}
