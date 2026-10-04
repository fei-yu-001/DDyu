import { apiRequest } from "@/shared/api/client";
import { createObjectDecoder, hasShape, isArrayOf, isBoolean, isNumber, isOneOf, isString } from "@/shared/api/decoder";
import { accountIQListPath } from "./account-iq-query";

export type IQVerdict = "pass" | "fail" | "unknown";

const isIQVerdict = isOneOf("pass", "fail", "unknown");

export type IQProbeItem = {
  accountId: number;
  name: string;
  email: string;
  verdict: IQVerdict;
  score: number;
  attempts: number;
  model: string;
  answerTail: string;
  checkedAt: string;
  nextCheckAt: string;
  exempt: boolean;
  blocking: boolean;
  enabled: boolean;
  authStatus: string;
  lastRequestId: string;
};

export type IQProbeList = {
  items: IQProbeItem[];
  page: number;
  pageSize: number;
  total: number;
};

export type IQSummaryData = {
  total: number;
  pass: number;
  fail: number;
  unknown: number;
  exempt: number;
  blocking: number;
};

export type IQSummary = {
  enabled: boolean;
  staleAfter: string;
  summary: IQSummaryData;
};

export type IQScanResult = {
  total: number;
  pass: number;
  fail: number;
  unknown: number;
  failed: number;
  skipped: boolean;
  startedAt: string;
  finishedAt: string;
};

/** The per-account result of a re-probe. Narrower than IQProbeItem: the
 *  re-probe endpoints do not echo account identity, routing or exemption state
 *  beyond what the probe itself produced. */
export type IQProbeResult = {
  accountId: number;
  verdict: IQVerdict;
  score: number;
  attempts: number;
  model: string;
  answerTail: string;
  checkedAt: string;
  nextCheckAt: string;
  exempt: boolean;
};

/** timedOut means the 8-minute request budget ran out mid-batch. The items
 *  that did finish are real, so a caller must render them rather than treating
 *  the whole response as a failure. */
export type IQProbeBatchResult = {
  items: IQProbeResult[];
  timedOut: boolean;
};

export type IQExemptResult = {
  accountId: number;
  verdict: IQVerdict;
  exempt: boolean;
  updatedAt: string;
};

/** The largest batch the backend will probe in one request. Exceeding it is a
 *  400, so the UI must cap the selection rather than discover the limit. */
export const IQ_MAX_BATCH_PROBES = 20;
/** The largest scan the backend will run from a browser. */
export const IQ_MAX_SWEEP_ACCOUNTS = 200;

// The list decoder repeats the item shape inline because createObjectDecoder
// builds a whole-object decoder, not a reusable field map.
const decodeIQProbeList = createObjectDecoder<IQProbeList>("iq probe list", {
  items: isArrayOf(hasShape({
    accountId: isNumber,
    name: isString,
    email: isString,
    verdict: isIQVerdict,
    score: isNumber,
    attempts: isNumber,
    model: isString,
    answerTail: isString,
    checkedAt: isString,
    nextCheckAt: isString,
    exempt: isBoolean,
    blocking: isBoolean,
    enabled: isBoolean,
    authStatus: isString,
    lastRequestId: isString,
  })),
  page: isNumber,
  pageSize: isNumber,
  total: isNumber,
});

const decodeIQSummary = createObjectDecoder<IQSummary>("iq summary", {
  enabled: isBoolean,
  staleAfter: isString,
  summary: hasShape({
    total: isNumber,
    pass: isNumber,
    fail: isNumber,
    unknown: isNumber,
    exempt: isNumber,
    blocking: isNumber,
  }),
});

const decodeIQScanResult = createObjectDecoder<IQScanResult>("iq scan", {
  total: isNumber,
  pass: isNumber,
  fail: isNumber,
  unknown: isNumber,
  failed: isNumber,
  skipped: isBoolean,
  startedAt: isString,
  finishedAt: isString,
});

const decodeIQProbeResult = createObjectDecoder<IQProbeResult>("iq probe result", {
  accountId: isNumber,
  verdict: isIQVerdict,
  score: isNumber,
  attempts: isNumber,
  model: isString,
  answerTail: isString,
  checkedAt: isString,
  nextCheckAt: isString,
  exempt: isBoolean,
});

const decodeIQProbeBatch = createObjectDecoder<IQProbeBatchResult>("iq probe batch", {
  items: isArrayOf(hasShape({
    accountId: isNumber,
    verdict: isIQVerdict,
    score: isNumber,
    attempts: isNumber,
    model: isString,
    answerTail: isString,
    checkedAt: isString,
    nextCheckAt: isString,
    exempt: isBoolean,
  })),
  timedOut: isBoolean,
});

const decodeIQExemptResult = createObjectDecoder<IQExemptResult>("iq exemption", {
  accountId: isNumber,
  verdict: isIQVerdict,
  exempt: isBoolean,
  updatedAt: isString,
});

export function listIQProbes(input: { page: number; pageSize: number; verdict?: string; exempt?: boolean; search?: string }): Promise<IQProbeList> {
  return apiRequest(accountIQListPath(input), {}, decodeIQProbeList);
}

export function getIQSummary(): Promise<IQSummary> {
  return apiRequest("/api/admin/v1/account-iq/summary", {}, decodeIQSummary);
}

export function runIQSweep(limit: number): Promise<IQScanResult> {
  return apiRequest(`/api/admin/v1/account-iq/sweep?limit=${limit}`, { method: "POST" }, decodeIQScanResult);
}

export function probeIQAccount(accountId: number): Promise<IQProbeResult> {
  return apiRequest(`/api/admin/v1/account-iq/${accountId}/probe`, { method: "POST" }, decodeIQProbeResult);
}

export function probeIQAccounts(accountIds: number[]): Promise<IQProbeBatchResult> {
  return apiRequest("/api/admin/v1/account-iq/probe", { method: "POST", body: { accountIds } }, decodeIQProbeBatch);
}

export function setIQExempt(accountId: number, exempt: boolean): Promise<IQExemptResult> {
  return apiRequest(`/api/admin/v1/account-iq/${accountId}/exempt`, { method: "PUT", body: { exempt } }, decodeIQExemptResult);
}
