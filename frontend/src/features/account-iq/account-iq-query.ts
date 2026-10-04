const ACCOUNT_IQ_LIST_PATH = "/api/admin/v1/account-iq";

export type AccountIQListInput = {
  page: number;
  pageSize: number;
  verdict?: string;
  exempt?: boolean;
  search?: string;
};

/** Builds the verdict-table path. Absent filters are omitted rather than sent
 *  empty: the backend treats an empty `verdict` as "no filter", but an empty
 *  `exempt` is a 400, and silently dropping a filter the operator chose would be
 *  worse than an explicit query string. */
export function accountIQListPath(input: AccountIQListInput): string {
  const query = new URLSearchParams({ page: String(input.page), pageSize: String(input.pageSize) });
  const verdict = input.verdict?.trim();
  if (verdict) query.set("verdict", verdict);
  if (input.exempt !== undefined) query.set("exempt", String(input.exempt));
  const search = input.search?.trim();
  if (search) query.set("search", search);
  return `${ACCOUNT_IQ_LIST_PATH}?${query}`;
}

/** A probe failure is not a verdict. The backend records a transport failure as
 *  `unknown` with zero attempts, and the UI must not dress that up as a failed
 *  account — the two mean opposite things for routing. */
export function isUnjudged(item: { verdict: string; attempts: number; checkedAt: string }): boolean {
  if (item.verdict !== "unknown") return false;
  return item.attempts === 0 || item.checkedAt.startsWith("0001-01-01");
}

/** A Go zero time serialises as 0001-01-01T00:00:00Z. Treat it as "never"
 *  rather than rendering year 1 in the table. */
export function hasIQCheckedAt(checkedAt: string): boolean {
  return checkedAt.length > 0 && !checkedAt.startsWith("0001-01-01");
}
