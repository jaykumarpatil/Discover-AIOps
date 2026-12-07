package com.discoveraiops.inventory.web;

import com.discoveraiops.inventory.config.NonProdCondition;
import io.opentelemetry.api.trace.Span;
import io.opentelemetry.api.trace.StatusCode;
import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import org.springframework.context.annotation.Conditional;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RequestMethod;
import org.springframework.web.bind.annotation.RequestParam;
import org.springframework.web.bind.annotation.RestController;

/**
 * Layer 2 3-Layer prod Chaos Exclusion: bean is NOT registered when APP_ENV == "prod",
 * causing all /chaos/* routes to return HTTP 404 naturally.
 */
@RestController
@RequestMapping("/chaos")
@Conditional(NonProdCondition.class)
public class ChaosController {

    private static final int MAX_LATENCY_MS = 10_000;
    private static final int MAX_HEAP_MB = 64;
    private static final int BYTES_PER_MB = 1024 * 1024;

    private final List<byte[]> retainedHeap = new ArrayList<>();

    @RequestMapping(value = {"/error", "/500"}, method = {RequestMethod.GET, RequestMethod.POST})
    public ResponseEntity<Map<String, Object>> injectError(
        @RequestParam(name = "message", defaultValue = "Injected chaos HTTP 500 failure") String message
    ) {
        Span.current().setStatus(StatusCode.ERROR, message);
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("chaos", "error");
        body.put("detail", message);
        return ResponseEntity.status(HttpStatus.INTERNAL_SERVER_ERROR).body(body);
    }

    @RequestMapping(value = "/latency", method = {RequestMethod.GET, RequestMethod.POST})
    public ResponseEntity<Map<String, Object>> injectLatency(
        @RequestParam(name = "ms", defaultValue = "200") int ms
    ) {
        int bounded = Math.max(0, Math.min(ms, MAX_LATENCY_MS));
        try {
            Thread.sleep(bounded);
        } catch (InterruptedException ex) {
            Thread.currentThread().interrupt();
        }
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("chaos", "latency");
        body.put("injected_ms", bounded);
        return ResponseEntity.ok(body);
    }

    @RequestMapping(value = {"/memory", "/oom"}, method = {RequestMethod.GET, RequestMethod.POST})
    public ResponseEntity<Map<String, Object>> injectHeapPressure(
        @RequestParam(name = "mb", defaultValue = "4") int mb,
        @RequestParam(name = "clear", defaultValue = "false") boolean clear
    ) {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("chaos", "memory");
        synchronized (retainedHeap) {
            if (clear) {
                int cleared = retainedHeap.size();
                retainedHeap.clear();
                body.put("action", "cleared");
                body.put("cleared_chunks", cleared);
                body.put("retained_mb", 0);
                return ResponseEntity.ok(body);
            }

            int currentMb = retainedHeap.stream().mapToInt(arr -> arr.length / BYTES_PER_MB).sum();
            int allocMb = Math.max(0, Math.min(mb, MAX_HEAP_MB - currentMb));
            if (allocMb > 0) {
                byte[] block = new byte[allocMb * BYTES_PER_MB];
                for (int i = 0; i < block.length; i += 4096) {
                    block[i] = 1;
                }
                retainedHeap.add(block);
            }
            int updatedMb = retainedHeap.stream().mapToInt(arr -> arr.length / BYTES_PER_MB).sum();
            body.put("action", "allocated");
            body.put("allocated_mb", allocMb);
            body.put("retained_mb", updatedMb);
            return ResponseEntity.ok(body);
        }
    }
}
