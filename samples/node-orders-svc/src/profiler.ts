import { Session } from "node:inspector/promises";
import os from "node:os";
import v8 from "node:v8";
import Fastify, { type FastifyInstance } from "fastify";

interface SamplingProfileNode {
  callFrame?: {
    functionName?: string;
    url?: string;
    lineNumber?: number;
  };
  selfSize?: number;
  children?: SamplingProfileNode[];
}

export interface HotspotEntry {
  symbol: string;
  metric: string;
  pct: number;
}

export interface HeapProfileSnapshot {
  language: "node";
  source: "v8_heap";
  pod: string;
  captured_at: string;
  top_hotspots: HotspotEntry[];
  heap_used_bytes: number;
  v8_heap_statistics: {
    used_heap_size: number;
    total_heap_size: number;
    heap_size_limit: number;
    malloced_memory: number;
    external_memory: number;
  };
  raw_summary: string;
}

const MAX_SAMPLE_MS = 3000;
const DEFAULT_SAMPLE_MS = 250;

function flattenSamplingNodes(node: SamplingProfileNode | undefined, acc: Map<string, number>): void {
  if (!node) return;
  const selfSize = node.selfSize ?? 0;
  if (selfSize > 0) {
    const fn = node.callFrame?.functionName || "(anonymous)";
    const url = node.callFrame?.url || "native";
    const line = node.callFrame?.lineNumber ?? 0;
    const symbol = `${fn} (${url}:${line})`;
    acc.set(symbol, (acc.get(symbol) ?? 0) + selfSize);
  }
  if (Array.isArray(node.children)) {
    for (const child of node.children) {
      flattenSamplingNodes(child, acc);
    }
  }
}

/**
 * Captures a bounded V8 heap statistics + sampling HeapProfiler snapshot via node:inspector.
 * Strictly avoids stop-the-world HeapProfiler.takeHeapSnapshot to prevent event-loop stalls.
 */
export async function captureSamplingHeapProfile(sampleMs = DEFAULT_SAMPLE_MS): Promise<HeapProfileSnapshot> {
  const boundedMs = Math.max(25, Math.min(sampleMs, MAX_SAMPLE_MS));
  const heapStats = v8.getHeapStatistics();

  const hotspotsMap = new Map<string, number>();
  const session = new Session();
  session.connect();
  try {
    await session.post("HeapProfiler.enable");
    await session.post("HeapProfiler.startSampling", {
      samplingInterval: 32768
    });
    await new Promise((resolveFn) => setTimeout(resolveFn, boundedMs));
    const result = (await session.post("HeapProfiler.stopSampling")) as {
      profile?: { head?: SamplingProfileNode };
    };
    flattenSamplingNodes(result?.profile?.head, hotspotsMap);
    await session.post("HeapProfiler.disable");
  } finally {
    session.disconnect();
  }

  const totalSampled = Array.from(hotspotsMap.values()).reduce((sum, n) => sum + n, 0);
  const topHotspots: HotspotEntry[] = Array.from(hotspotsMap.entries())
    .sort((a, b) => b[1] - a[1])
    .slice(0, 10)
    .map(([symbol, bytes]) => ({
      symbol,
      metric: "alloc_bytes",
      pct: totalSampled > 0 ? Number(((bytes / totalSampled) * 100).toFixed(2)) : 0
    }));

  const rawSummary = `v8_heap used=${heapStats.used_heap_size} total=${heapStats.total_heap_size} limit=${heapStats.heap_size_limit} sampled_bytes=${totalSampled} window_ms=${boundedMs}`.slice(
    0,
    4096
  );

  return {
    language: "node",
    source: "v8_heap",
    pod: process.env.HOSTNAME ?? os.hostname(),
    captured_at: new Date().toISOString(),
    top_hotspots: topHotspots,
    heap_used_bytes: heapStats.used_heap_size,
    v8_heap_statistics: {
      used_heap_size: heapStats.used_heap_size,
      total_heap_size: heapStats.total_heap_size,
      heap_size_limit: heapStats.heap_size_limit,
      malloced_memory: heapStats.malloced_memory,
      external_memory: heapStats.external_memory
    },
    raw_summary: rawSummary
  };
}

export function buildAdminApp(): FastifyInstance {
  const admin = Fastify({ logger: false });
  let captureInProgress = false;

  admin.get("/debug/heap", async (request, reply) => {
    if (captureInProgress) {
      return reply.code(429).send({
        error: "another heap sampling capture is already in progress on this pod",
        code: "PROFILER_BUSY"
      });
    }

    const query = request.query as { ms?: string; seconds?: string } | undefined;
    let sampleMs = DEFAULT_SAMPLE_MS;
    if (query?.ms) {
      const parsed = Number.parseInt(query.ms, 10);
      if (Number.isFinite(parsed) && parsed > 0) sampleMs = parsed;
    } else if (query?.seconds) {
      const parsed = Number.parseFloat(query.seconds);
      if (Number.isFinite(parsed) && parsed > 0) sampleMs = Math.round(parsed * 1000);
    }

    captureInProgress = true;
    try {
      const snapshot = await captureSamplingHeapProfile(sampleMs);
      return reply.code(200).send(snapshot);
    } finally {
      captureInProgress = false;
    }
  });

  return admin;
}
