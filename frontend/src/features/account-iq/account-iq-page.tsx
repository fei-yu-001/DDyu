import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Brain, Ban, CheckCircle2, HelpCircle, RefreshCw, Search, ShieldOff, Sparkles, Users } from "lucide-react";
import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import {
  IQ_MAX_BATCH_PROBES,
  IQ_MAX_SWEEP_ACCOUNTS,
  getIQSummary,
  listIQProbes,
  probeIQAccount,
  probeIQAccounts,
  runIQSweep,
  setIQExempt,
  type IQProbeItem,
  type IQVerdict,
} from "@/features/account-iq/account-iq-api";
import { hasIQCheckedAt, isUnjudged } from "@/features/account-iq/account-iq-query";
import { EmptyState, ErrorState, TableLoadingRow } from "@/shared/components/data-state";
import { PageHeader } from "@/shared/components/page-header";
import { Pagination } from "@/shared/components/pagination";
import { useDebouncedValue } from "@/shared/hooks/use-debounced-value";
import { cn } from "@/shared/lib/cn";
import { formatCompactDateTime } from "@/shared/lib/format";

const SWEEP_TOAST_ID = "account-iq-sweep";
const PROBE_TOAST_ID = "account-iq-probe";
const BATCH_TOAST_ID = "account-iq-probe-batch";
const EXEMPT_TOAST_ID = "account-iq-exempt";

const SWEEP_LIMITS = [10, 25, 50, 100, IQ_MAX_SWEEP_ACCOUNTS] as const;
const PAGE_SIZES = [20, 50, 100] as const;

type ExemptFilter = "all" | "on" | "off";
type VerdictFilter = "all" | IQVerdict;

export function AccountIQPage() {
  const { t, i18n } = useTranslation();
  const queryClient = useQueryClient();

  const [verdict, setVerdict] = useState<VerdictFilter>("all");
  const [exempt, setExempt] = useState<ExemptFilter>("all");
  const [search, setSearch] = useState("");
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(20);
  const [sweepLimit, setSweepLimit] = useState(50);
  const [selected, setSelected] = useState<Set<number>>(() => new Set());
  const [probingAccountID, setProbingAccountID] = useState<number | null>(null);
  const debouncedSearch = useDebouncedValue(search);

  const summaryQuery = useQuery({
    queryKey: ["account-iq", "summary"],
    queryFn: getIQSummary,
    refetchInterval: 30_000,
  });

  const listQuery = useQuery({
    queryKey: ["account-iq", "list", page, pageSize, verdict, exempt, debouncedSearch],
    queryFn: () => listIQProbes({
      page,
      pageSize,
      verdict: verdict === "all" ? undefined : verdict,
      // The backend 400s on an empty `exempt`, so "not exempted" has to be sent
      // as an explicit false rather than left unset.
      exempt: exempt === "all" ? undefined : exempt === "on",
      search: debouncedSearch || undefined,
    }),
    placeholderData: keepPreviousData,
  });

  const rows = useMemo(() => listQuery.data?.items ?? [], [listQuery.data?.items]);
  const allSelected = rows.length > 0 && rows.every((row) => selected.has(row.accountId));
  const selectedIDs = useMemo(
    () => rows.filter((row) => selected.has(row.accountId)).map((row) => row.accountId),
    [rows, selected],
  );
  const overLimit = selectedIDs.length > IQ_MAX_BATCH_PROBES;

  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: ["account-iq"] });
  };

  const sweepMutation = useMutation({
    mutationFn: () => runIQSweep(sweepLimit),
    onMutate: () => toast.loading(t("accountIQ.accountIQ.sweeping"), { id: SWEEP_TOAST_ID }),
    onSuccess: (result) => {
      refresh();
      // `skipped` means the service declined to start (gate off, or another scan
      // already holds the lock). Reporting it as "0 of 0 passed" would read as
      // good news, so it gets its own message.
      if (result.skipped) {
        toast.warning(t("accountIQ.accountIQ.sweepSkipped"), { id: SWEEP_TOAST_ID });
        return;
      }
      toast.success(
        t("accountIQ.accountIQ.sweepDone", {
          pass: result.pass,
          fail: result.fail,
          unknown: result.unknown,
          failed: result.failed,
        }),
        { id: SWEEP_TOAST_ID },
      );
    },
    onError: (error) => toast.error(error instanceof Error ? error.message : t("accountIQ.accountIQ.sweepFailed"), { id: SWEEP_TOAST_ID }),
  });

  const probeMutation = useMutation({
    mutationFn: (accountId: number) => probeIQAccount(accountId),
    onMutate: (accountId) => {
      setProbingAccountID(accountId);
      return toast.loading(t("accountIQ.accountIQ.recheckOne", { id: accountId }), { id: PROBE_TOAST_ID });
    },
    onSuccess: (result) => {
      refresh();
      toast.success(
        t("accountIQ.accountIQ.recheckDone", { verdict: t(`accountIQ.accountIQ.verdict${cap(result.verdict)}`) }),
        { id: PROBE_TOAST_ID },
      );
    },
    onError: (error) => toast.error(error instanceof Error ? error.message : t("accountIQ.accountIQ.recheckFailed"), { id: PROBE_TOAST_ID }),
    onSettled: () => setProbingAccountID(null),
  });

  const batchMutation = useMutation({
    mutationFn: () => probeIQAccounts(selectedIDs),
    onMutate: () => toast.loading(t("accountIQ.accountIQ.recheckSelectedCount", { count: selectedIDs.length }), { id: BATCH_TOAST_ID }),
    onSuccess: (result) => {
      setSelected(new Set());
      refresh();
      // A timed-out batch still returns the probes that finished. Those verdicts
      // are committed server-side, so they are shown rather than discarded; only
      // the remainder is left undone.
      if (result.timedOut) {
        toast.warning(t("accountIQ.accountIQ.recheckBatchTimedOut", { count: result.items.length }), { id: BATCH_TOAST_ID });
        return;
      }
      toast.success(t("accountIQ.accountIQ.recheckBatchDone", { count: result.items.length }), { id: BATCH_TOAST_ID });
    },
    onError: (error) => toast.error(error instanceof Error ? error.message : t("accountIQ.accountIQ.recheckFailed"), { id: BATCH_TOAST_ID }),
  });

  const exemptMutation = useMutation({
    mutationFn: ({ accountId, exempt: next }: { accountId: number; exempt: boolean }) => setIQExempt(accountId, next),
    onMutate: ({ accountId }) => toast.loading(t("accountIQ.accountIQ.recheckOne", { id: accountId }), { id: EXEMPT_TOAST_ID }),
    onSuccess: (result) => {
      refresh();
      toast.success(
        result.exempt
          ? t("accountIQ.accountIQ.exemptDone", { id: result.accountId })
          : t("accountIQ.accountIQ.unexemptDone", { id: result.accountId }),
        { id: EXEMPT_TOAST_ID },
      );
    },
    onError: (error) => toast.error(error instanceof Error ? error.message : t("accountIQ.accountIQ.exemptFailed"), { id: EXEMPT_TOAST_ID }),
  });

  const busy = sweepMutation.isPending || batchMutation.isPending || exemptMutation.isPending;
  const summary = summaryQuery.data;
  // Never-probed accounts have no probe row, so the backend's `unknown` counter
  // covers only the probed-but-undecided ones. Clamp both derived figures: the
  // summary counts enabled+active accounts while a probe row can outlive a
  // disabled account, and the subtraction must not go negative.
  const undecided = summary ? Math.max(0, summary.summary.unknown) : 0;
  const untested = summary
    ? Math.max(0, summary.summary.total - summary.summary.pass - summary.summary.fail - undecided)
    : 0;

  if (summaryQuery.isError && !summary) {
    return (
      <div className="space-y-6">
        <PageHeader title={t("accountIQ.accountIQ.title")} description={t("accountIQ.accountIQ.description")} />
        <ErrorState message={summaryQuery.error.message} onRetry={() => void summaryQuery.refetch()} />
      </div>
    );
  }

  return (
    <div className="space-y-6">
      <PageHeader
        title={t("accountIQ.accountIQ.title")}
        description={t("accountIQ.accountIQ.description")}
        actions={(
          <>
            <Button
              variant="secondary"
              size="sm"
              disabled={busy}
              onClick={() => {
                if (!window.confirm(t("accountIQ.accountIQ.sweepTitle") + "\n\n" + t("accountIQ.accountIQ.sweepDescription", { count: sweepLimit }))) return;
                sweepMutation.mutate();
              }}
            >
              <Brain className={cn(sweepMutation.isPending && "animate-pulse")} />
              {sweepMutation.isPending
                ? t("accountIQ.accountIQ.sweeping")
                : t("accountIQ.accountIQ.sweepButtonLabel", { count: sweepLimit })}
            </Button>
            <Select
              value={String(sweepLimit)}
              onValueChange={(value) => setSweepLimit(Number(value))}
              disabled={busy}
            >
              <SelectTrigger className="h-8 w-auto min-w-32" aria-label={t("accountIQ.accountIQ.sweepLimit")}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {SWEEP_LIMITS.map((limit) => <SelectItem key={limit} value={String(limit)}>{limit}</SelectItem>)}
              </SelectContent>
            </Select>
            <Button variant="ghost" size="icon" className="size-8" onClick={refresh} disabled={listQuery.isFetching || summaryQuery.isFetching} aria-label={t("common.refresh")}>
              <RefreshCw className={cn("size-4", (listQuery.isFetching || summaryQuery.isFetching) && "animate-spin")} />
            </Button>
          </>
        )}
      />

      {summary ? (
        <section className="overflow-hidden rounded-lg border border-dashed border-amber-500/50 bg-amber-500/5 px-4 py-3 text-xs sm:px-5">
          <p className={cn(summary.enabled ? "text-muted-foreground" : "font-medium text-amber-700 dark:text-amber-400")}>
            {summary.enabled
              ? t("accountIQ.accountIQ.gateOn")
              : t("accountIQ.accountIQ.gateOff")}
          </p>
          {!summary.enabled ? <p className="mt-1 text-muted-foreground">{t("accountIQ.accountIQ.gateOffHint")}</p> : null}
          {summary.enabled ? (
            <p className="mt-1 text-muted-foreground">{t("accountIQ.accountIQ.staleAfter", { value: summary.staleAfter })}</p>
          ) : null}
        </section>
      ) : null}

      {summary ? (
        <section className="grid overflow-hidden rounded-lg bg-card sm:grid-cols-2 xl:grid-cols-3" aria-label={t("accountIQ.accountIQ.overview")}>
          <Metric icon={Users} label={t("accountIQ.accountIQ.total")} value={String(summary.summary.total)} detail={t("accountIQ.accountIQ.totalHelp")} />
          <Metric icon={CheckCircle2} label={t("accountIQ.accountIQ.pass")} value={String(summary.summary.pass)} detail={t("accountIQ.accountIQ.passHelp")} tone="good" />
          <Metric icon={Ban} label={t("accountIQ.accountIQ.fail")} value={String(summary.summary.fail)} detail={t("accountIQ.accountIQ.failHelp")} tone={summary.summary.fail ? "bad" : undefined} />
          {/* `unknown` counts accounts that carry a probe row but reached no
              verdict. Accounts never probed at all have no row, so they are
              invisible to that counter — subtracting it out is the only way the
              panel can say how much of the pool is actually untested. */}
          <Metric icon={HelpCircle} label={t("accountIQ.accountIQ.unknown")} value={String(undecided)} detail={t("accountIQ.accountIQ.unknownHelp")} />
          <Metric icon={Sparkles} label={t("accountIQ.accountIQ.untested")} value={String(untested)} detail={t("accountIQ.accountIQ.untestedHelp")} />
          <Metric icon={ShieldOff} label={t("accountIQ.accountIQ.exempt")} value={String(summary.summary.exempt)} detail={t("accountIQ.accountIQ.exemptHelp")} />
          <Metric icon={ShieldOff} label={t("accountIQ.accountIQ.blocking")} value={String(summary.summary.blocking)} detail={t("accountIQ.accountIQ.blockingHelp")} tone={summary.summary.blocking ? "bad" : "good"} />
        </section>
      ) : null}

      <section className="overflow-hidden rounded-lg bg-card">
        <div className="flex flex-col gap-3 border-b px-4 py-4 sm:flex-row sm:items-start sm:justify-between sm:px-5">
          <div>
            <h2 className="text-sm font-medium">{t("accountIQ.accountIQ.accountsTitle")}</h2>
            <p className="mt-1 text-xs text-muted-foreground">
              {listQuery.data
                ? t("accountIQ.accountIQ.accountsHint", { shown: rows.length, total: listQuery.data.total })
                : t("accountIQ.accountIQ.unjudgedHint")}
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-1.5">
            <div className="relative">
              <Search className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" />
              <Input
                className="h-8 w-44 pl-8"
                value={search}
                onChange={(event) => { setSearch(event.target.value); setPage(1); setSelected(new Set()); }}
                placeholder={t("accountIQ.accountIQ.search")}
              />
            </div>
            <FilterSelect
              value={verdict}
              onChange={(value) => { setVerdict(value as VerdictFilter); setPage(1); setSelected(new Set()); }}
              items={[
                ["all", t("accountIQ.accountIQ.verdictAll")],
                ["pass", t("accountIQ.accountIQ.verdictPass")],
                ["fail", t("accountIQ.accountIQ.verdictFail")],
                ["unknown", t("accountIQ.accountIQ.verdictUnknown")],
              ]}
            />
            <FilterSelect
              value={exempt}
              onChange={(value) => { setExempt(value as ExemptFilter); setPage(1); setSelected(new Set()); }}
              items={[
                ["all", t("accountIQ.accountIQ.exemptAll")],
                ["on", t("accountIQ.accountIQ.exemptOn")],
                ["off", t("accountIQ.accountIQ.exemptOff")],
              ]}
            />
            <Button
              type="button"
              variant="secondary"
              size="sm"
              disabled={selectedIDs.length === 0 || overLimit || busy}
              title={t("accountIQ.accountIQ.recheckCostNote")}
              onClick={() => {
                if (!window.confirm(t("accountIQ.accountIQ.recheckSelectedCount", { count: selectedIDs.length }) + "\n\n" + t("accountIQ.accountIQ.recheckCostNote"))) return;
                batchMutation.mutate();
              }}
            >
              <Brain />
              {selectedIDs.length
                ? t("accountIQ.accountIQ.recheckSelectedCount", { count: selectedIDs.length })
                : t("accountIQ.accountIQ.recheckSelected")}
            </Button>
          </div>
        </div>

        {overLimit ? (
          <p className="border-b px-4 py-2 text-xs text-destructive sm:px-5">
            {t("accountIQ.accountIQ.recheckTooMany", { max: IQ_MAX_BATCH_PROBES, count: selectedIDs.length })}
          </p>
        ) : null}

        <div className="overflow-x-auto">
          <Table className="min-w-[960px]">
            <TableHeader>
              <TableRow>
                <TableHead className="w-10 px-3">
                  <Checkbox
                    checked={allSelected ? true : selectedIDs.length > 0 ? "indeterminate" : false}
                    disabled={rows.length === 0}
                    onCheckedChange={(checked) => setSelected((current) => {
                      const next = new Set(current);
                      rows.forEach((row) => {
                        if (checked === true) next.add(row.accountId);
                        else next.delete(row.accountId);
                      });
                      return next;
                    })}
                    aria-label={t("common.selectPage")}
                  />
                </TableHead>
                <TableHead>{t("accountIQ.accountIQ.account")}</TableHead>
                <TableHead>{t("accountIQ.accountIQ.verdict")}</TableHead>
                <TableHead>{t("accountIQ.accountIQ.routing")}</TableHead>
                <TableHead className="text-right">{t("accountIQ.accountIQ.attempts")}</TableHead>
                <TableHead>{t("accountIQ.accountIQ.answer")}</TableHead>
                <TableHead>{t("accountIQ.accountIQ.checkedAt")}</TableHead>
                <TableHead>{t("accountIQ.accountIQ.nextCheck")}</TableHead>
                <TableHead className="text-right">{t("accountIQ.accountIQ.actions")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {listQuery.isError ? (
                <TableRow>
                  <TableCell colSpan={9} className="p-0">
                    <ErrorState message={listQuery.error.message} onRetry={() => void listQuery.refetch()} />
                  </TableCell>
                </TableRow>
              ) : listQuery.isPending ? (
                <TableLoadingRow colSpan={9} />
              ) : rows.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={9}>
                    <EmptyState message={t("accountIQ.accountIQ.noAccounts")} />
                  </TableCell>
                </TableRow>
              ) : rows.map((row) => (
                <IQRow
                  key={row.accountId}
                  item={row}
                  selected={selected.has(row.accountId)}
                  probing={probingAccountID === row.accountId}
                  busy={busy}
                  onToggleSelected={() => setSelected((current) => {
                    const next = new Set(current);
                    if (next.has(row.accountId)) next.delete(row.accountId);
                    else next.add(row.accountId);
                    return next;
                  })}
                  onRecheck={() => {
                    if (!window.confirm(t("accountIQ.accountIQ.recheckOne", { id: row.accountId }) + "\n\n" + t("accountIQ.accountIQ.recheckCostNote"))) return;
                    probeMutation.mutate(row.accountId);
                  }}
                  onToggleExempt={() => {
                    const next = !row.exempt;
                    const message = next
                      ? t("accountIQ.accountIQ.exemptTitle", { id: row.accountId }) + "\n\n" + t("accountIQ.accountIQ.exemptDescription")
                      : t("accountIQ.accountIQ.unexemptTitle", { id: row.accountId }) + "\n\n" + t("accountIQ.accountIQ.unexemptDescription");
                    if (!window.confirm(message)) return;
                    exemptMutation.mutate({ accountId: row.accountId, exempt: next });
                  }}
                  language={i18n.language}
                />
              ))}
            </TableBody>
          </Table>
        </div>

        {listQuery.data && listQuery.data.total > 0 ? (
          <div className="border-t px-4 py-3 sm:px-5">
            <Pagination
              page={listQuery.data.page}
              pageSize={listQuery.data.pageSize}
              total={listQuery.data.total}
              pageSizeOptions={[...PAGE_SIZES]}
              onPageChange={(value) => { setPage(value); setSelected(new Set()); }}
              onPageSizeChange={(value) => { setPageSize(value); setPage(1); setSelected(new Set()); }}
            />
          </div>
        ) : null}
      </section>
    </div>
  );
}

function IQRow({
  item,
  selected,
  probing,
  busy,
  onToggleSelected,
  onRecheck,
  onToggleExempt,
  language,
}: {
  item: IQProbeItem;
  selected: boolean;
  probing: boolean;
  busy: boolean;
  onToggleSelected: () => void;
  onRecheck: () => void;
  onToggleExempt: () => void;
  language: string;
}) {
  const { t } = useTranslation();
  const unjudged = isUnjudged(item);
  const checked = hasIQCheckedAt(item.checkedAt);

  return (
    <TableRow className={cn(selected && "bg-muted/50")}>
      <TableCell className="px-3">
        <label className="flex size-8 cursor-pointer items-center justify-center">
          <Checkbox checked={selected} onCheckedChange={onToggleSelected} />
        </label>
      </TableCell>
      <TableCell>
        <div className="font-mono text-xs text-muted-foreground">#{item.accountId}</div>
        <div className="text-sm">{item.email || item.name || "-"}</div>
      </TableCell>
      <TableCell>
        <VerdictBadge verdict={item.verdict} unjudged={unjudged} />
      </TableCell>
      <TableCell className="whitespace-nowrap text-xs text-muted-foreground">
        {!item.enabled
          ? t("accountIQ.accountIQ.routingDisabled")
          : item.blocking
            ? <span className="font-medium text-destructive">{t("accountIQ.accountIQ.routingBlocked")}</span>
            : item.exempt
              ? t("accountIQ.accountIQ.routingExempt")
              : t("accountIQ.accountIQ.routingRoutable")}
      </TableCell>
      <TableCell className="text-right font-mono tabular-nums">{item.attempts}</TableCell>
      <TableCell className="max-w-40">
        {item.answerTail
          ? <span className="block truncate font-mono text-xs" title={item.answerTail}>{item.answerTail}</span>
          : <span className="text-xs text-muted-foreground">-</span>}
      </TableCell>
      <TableCell className="whitespace-nowrap font-mono text-xs">
        {checked ? formatCompactDateTime(item.checkedAt, language) : t("accountIQ.accountIQ.neverChecked")}
      </TableCell>
      <TableCell className="whitespace-nowrap font-mono text-xs">
        {hasIQCheckedAt(item.nextCheckAt) ? formatCompactDateTime(item.nextCheckAt, language) : "-"}
      </TableCell>
      <TableCell className="text-right">
        <div className="flex items-center justify-end gap-1">
          <Button type="button" variant="ghost" size="sm" disabled={busy || probing} onClick={onRecheck} title={t("accountIQ.accountIQ.recheckCostNote")}>
            <RefreshCw className={cn(probing && "animate-spin")} />
            {probing ? t("accountIQ.accountIQ.rechecking") : t("accountIQ.accountIQ.recheck")}
          </Button>
          <Button type="button" variant="ghost" size="sm" disabled={busy} onClick={onToggleExempt}>
            {item.exempt ? t("accountIQ.accountIQ.unexemptAction") : t("accountIQ.accountIQ.exemptAction")}
          </Button>
        </div>
      </TableCell>
    </TableRow>
  );
}

function VerdictBadge({ verdict, unjudged }: { verdict: IQVerdict; unjudged: boolean }) {
  const { t } = useTranslation();
  if (verdict === "pass") {
    return <Badge variant="outline" className="whitespace-nowrap text-emerald-600 dark:text-emerald-400">{t("accountIQ.accountIQ.verdictPass")}</Badge>;
  }
  if (verdict === "fail") {
    return <Badge variant="outline" className="whitespace-nowrap text-destructive">{t("accountIQ.accountIQ.verdictFail")}</Badge>;
  }
  // An unjudged row and a genuinely undecided row share a verdict value, but
  // they mean opposite things for routing — a probe that never reached the model
  // is not a weak model. Say which one this is.
  return (
    <Badge variant="outline" className="whitespace-nowrap text-muted-foreground">
      {unjudged ? t("accountIQ.accountIQ.neverTested") : t("accountIQ.accountIQ.verdictUnknown")}
    </Badge>
  );
}

function FilterSelect({ value, onChange, items }: { value: string; onChange: (value: string) => void; items: string[][] }) {
  return (
    <Select value={value} onValueChange={onChange}>
      <SelectTrigger className="h-8 w-auto min-w-28"><SelectValue /></SelectTrigger>
      <SelectContent>{items.map(([itemValue, label]) => <SelectItem key={itemValue} value={itemValue}>{label}</SelectItem>)}</SelectContent>
    </Select>
  );
}

function Metric({ icon: Icon, label, value, detail, tone }: { icon: typeof Users; label: string; value: string; detail: string; tone?: "good" | "bad" }) {
  return (
    <div className="flex min-h-24 items-center gap-3 border-b p-4 last:border-b-0 sm:[&:nth-child(odd)]:border-r xl:border-b-0 xl:border-r xl:last:border-r-0">
      <span className={cn("flex size-9 shrink-0 items-center justify-center rounded-md bg-secondary text-muted-foreground", tone === "good" && "text-emerald-600 dark:text-emerald-400", tone === "bad" && "text-destructive")}>
        <Icon className="size-4" />
      </span>
      <div className="min-w-0">
        <p className="text-xs text-muted-foreground">{label}</p>
        <p className="mt-1 truncate text-lg font-medium tabular-nums">{value}</p>
        <p className="mt-1 line-clamp-2 text-[11px] text-muted-foreground">{detail}</p>
      </div>
    </div>
  );
}

function cap(value: string): string {
  return value.charAt(0).toUpperCase() + value.slice(1);
}
