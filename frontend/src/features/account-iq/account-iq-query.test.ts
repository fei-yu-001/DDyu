import assert from "node:assert/strict";
import { describe, it } from "node:test";

import { accountIQListPath, hasIQCheckedAt, isUnjudged } from "./account-iq-query.ts";

describe("accountIQListPath", () => {
  it("always carries page and pageSize", () => {
    assert.equal(accountIQListPath({ page: 1, pageSize: 20 }), "/api/admin/v1/account-iq?page=1&pageSize=20");
  });

  it("omits absent filters rather than sending them empty", () => {
    const path = accountIQListPath({ page: 2, pageSize: 50, verdict: undefined, exempt: undefined, search: undefined });
    assert.equal(path, "/api/admin/v1/account-iq?page=2&pageSize=50");
  });

  it("sends a false exemption filter explicitly, because the backend 400s on an empty one", () => {
    assert.equal(accountIQListPath({ page: 1, pageSize: 20, exempt: false }), "/api/admin/v1/account-iq?page=1&pageSize=20&exempt=false");
  });

  it("keeps every filter when all are set", () => {
    assert.equal(
      accountIQListPath({ page: 3, pageSize: 100, verdict: "fail", exempt: true, search: "feiyu" }),
      "/api/admin/v1/account-iq?page=3&pageSize=100&verdict=fail&exempt=true&search=feiyu",
    );
  });

  it("drops a whitespace-only verdict and search", () => {
    assert.equal(accountIQListPath({ page: 1, pageSize: 20, verdict: "  ", search: "   " }), "/api/admin/v1/account-iq?page=1&pageSize=20");
  });
});

describe("isUnjudged", () => {
  it("treats a never-probed account as unjudged", () => {
    assert.equal(isUnjudged({ verdict: "unknown", attempts: 0, checkedAt: "0001-01-01T00:00:00Z" }), true);
  });

  it("treats a probe that never reached upstream as unjudged", () => {
    // A transport failure is not evidence of degradation; the account is fine
    // and routes normally, so it must never read as a failure.
    assert.equal(isUnjudged({ verdict: "unknown", attempts: 0, checkedAt: "2026-10-01T02:30:09Z" }), true);
  });

  it("does not treat a genuinely undecided account as never-tested", () => {
    assert.equal(isUnjudged({ verdict: "unknown", attempts: 1, checkedAt: "2026-10-01T02:30:09Z" }), false);
  });

  it("never reports a decided verdict as unjudged", () => {
    assert.equal(isUnjudged({ verdict: "fail", attempts: 2, checkedAt: "2026-10-01T02:30:09Z" }), false);
    assert.equal(isUnjudged({ verdict: "pass", attempts: 1, checkedAt: "2026-10-01T02:30:09Z" }), false);
  });
});

describe("hasIQCheckedAt", () => {
  it("rejects the Go zero time", () => {
    assert.equal(hasIQCheckedAt("0001-01-01T00:00:00Z"), false);
    assert.equal(hasIQCheckedAt(""), false);
  });

  it("accepts a real timestamp", () => {
    assert.equal(hasIQCheckedAt("2026-10-01T02:30:09.6524254Z"), true);
  });
});
