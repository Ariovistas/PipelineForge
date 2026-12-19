import { describe, expect, it } from "vitest";
import { takeTokenFromHash } from "./api";
import { layout } from "./dag";
import { ago, bytes, can, duration, short, tone, trigger } from "./format";
import { href, parse } from "./route";
import type { GraphJob } from "./types";

const job = (id: string, needs: string[] = []): GraphJob => ({ id, needs, image: "x", argv: ["sh"], outputs: [], timeout_seconds: 60, resources: "small", level: 0, spec_hash: "" });

describe("route", () => {
  it("parses known pages and run detail", () => {
    expect(parse("")).toEqual({ page: "overview" });
    expect(parse("#/runs")).toEqual({ page: "runs" });
    expect(parse("#/runs/run_000012")).toEqual({ page: "run", id: "run_000012" });
    expect(parse("#/runs/run_000012/att_000014")).toEqual({ page: "run", id: "run_000012", attempt: "att_000014" });
    expect(parse("#/releases")).toEqual({ page: "releases" });
  });
  it("sends anything odd to safe pages", () => {
    expect(parse("#/runs/../../etc")).toEqual({ page: "runs" });
    expect(parse("#/runs/<script>")).toEqual({ page: "runs" });
    expect(parse("#/nope")).toEqual({ page: "overview" });
  });
  it("round-trips", () => {
    for (const h of ["#/", "#/runs", "#/runs/run_1", "#/runs/run_1/att_2", "#/admin", "#/audit", "#/editor", "#/previews"]) {
      expect(href(parse(h))).toBe(h);
    }
  });
});

describe("token", () => {
  it("takes a token from the hash", () => {
    const store = new Map<string, string>();
    const t = takeTokenFromHash({ hash: "#token=demo-token-0123456789abcdef" }, { setItem: (k, v) => void store.set(k, v) });
    expect(t).toBe("demo-token-0123456789abcdef");
    expect(store.get("pf.token")).toBe(t);
  });
  it("ignores short or odd tokens", () => {
    const set = () => {
      throw new Error("must not store");
    };
    expect(takeTokenFromHash({ hash: "#token=short" }, { setItem: set })).toBeNull();
    expect(takeTokenFromHash({ hash: "#/runs" }, { setItem: set })).toBeNull();
  });
});

describe("dag layout", () => {
  it("places jobs in columns by longest path", () => {
    const l = layout([job("lint"), job("test", ["lint"]), job("bundle", ["lint"]), job("package", ["test", "bundle"])]);
    const at = Object.fromEntries(l.nodes.map((n) => [n.id, n]));
    expect(at.lint.level).toBe(0);
    expect(at.test.level).toBe(1);
    expect(at.bundle.level).toBe(1);
    expect(at.package.level).toBe(2);
    expect(l.edges).toHaveLength(4);
    expect(at.package.x).toBeGreaterThan(at.test.x);
    expect(l.width).toBeGreaterThan(0);
  });
  it("puts a skip edge's target after its deepest need", () => {
    const l = layout([job("a"), job("b", ["a"]), job("c", ["a", "b"])]);
    expect(l.nodes.find((n) => n.id === "c")!.level).toBe(2);
  });
  it("refuses cycles", () => {
    expect(() => layout([job("a", ["b"]), job("b", ["a"])])).toThrow(/cycle/);
  });
  it("handles 100 jobs quickly", () => {
    const jobs = Array.from({ length: 100 }, (_, i) => job(`j${i}`, i ? [`j${Math.floor(i / 2)}`, ...(i > 3 ? [`j${i - 3}`] : [])] : []));
    const t = performance.now();
    const l = layout(jobs);
    expect(performance.now() - t).toBeLessThan(200);
    expect(l.nodes).toHaveLength(100);
  });
});

describe("format", () => {
  it("shortens digests", () => {
    expect(short("sha256:abcdef0123456789")).toBe("abcdef012345");
    expect(short(undefined)).toBe("");
  });
  it("formats time, size and duration", () => {
    const now = Date.parse("2026-12-18T10:00:00Z");
    expect(ago("2026-12-18T09:59:30Z", now)).toBe("30s ago");
    expect(ago("2026-12-18T07:00:00Z", now)).toBe("3h ago");
    expect(bytes(2048)).toBe("2.0 KiB");
    expect(duration(0.068)).toBe("68 ms");
    expect(duration(75)).toBe("1m 15s");
  });
  it("maps states to tones", () => {
    expect(tone("SUCCEEDED")).toBe("ok");
    expect(tone("QUARANTINED")).toBe("bad");
    expect(tone("STALE")).toBe("warn");
    expect(tone("RUNNING")).toBe("busy");
    expect(tone(undefined)).toBe("idle");
  });
  it("checks permissions", () => {
    expect(can(["view", "run.submit"], "run.submit")).toBe(true);
    expect(can(["view"], "release.approve")).toBe(false);
    expect(can(undefined, "view")).toBe(false);
  });
});

describe("trigger", () => {
  it("puts trigger keys into words", () => {
    expect(trigger("pr:21:8f839f84cf3d10bb542dac5007245c8c7b032bb9")).toBe("PR #21 @ 8f839f84");
    expect(trigger("push:8f839f84cf3d10bb542dac5007245c8c7b032bb9")).toBe("push @ 8f839f84");
    expect(trigger("manual:run_000213")).toBe("manual");
    expect(trigger("manual:burst-1")).toBe("manual (burst-1)");
    expect(trigger("odd")).toBe("odd");
  });
});
