package com.discoveraiops.inventory.web;

import com.discoveraiops.inventory.service.InventoryService;
import com.discoveraiops.inventory.service.InventoryService.InventorySnapshot;
import com.discoveraiops.inventory.service.InventoryService.ReservationOutcome;
import com.discoveraiops.inventory.service.InventoryService.ReservationStatus;
import com.fasterxml.jackson.annotation.JsonProperty;
import jakarta.servlet.http.HttpServletRequest;
import java.util.LinkedHashMap;
import java.util.Map;
import java.util.Optional;
import org.springframework.http.HttpStatus;
import org.springframework.http.ResponseEntity;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.PathVariable;
import org.springframework.web.bind.annotation.PostMapping;
import org.springframework.web.bind.annotation.RequestBody;
import org.springframework.web.bind.annotation.RequestMapping;
import org.springframework.web.bind.annotation.RestController;

@RestController
@RequestMapping("/inventory")
public class InventoryController {

    private final InventoryService inventoryService;

    public InventoryController(InventoryService inventoryService) {
        this.inventoryService = inventoryService;
    }

    @GetMapping("/{sku}")
    public ResponseEntity<Map<String, Object>> getInventory(
        @PathVariable("sku") String sku,
        HttpServletRequest request
    ) {
        String traceId = resolveTraceId(request);
        Optional<InventorySnapshot> maybeItem = inventoryService.findBySku(sku);
        if (maybeItem.isEmpty()) {
            return ResponseEntity.status(HttpStatus.NOT_FOUND)
                .body(errorBody("SKU not found", sku, traceId));
        }

        InventorySnapshot item = maybeItem.get();
        Map<String, String> links = new LinkedHashMap<>();
        links.put("self", "./inventory/" + item.sku());
        links.put("reserve", "./inventory/reserve");

        Map<String, Object> body = new LinkedHashMap<>();
        body.put("sku", item.sku());
        body.put("name", item.name());
        body.put("available_quantity", item.availableQuantity());
        body.put("reserved_quantity", item.reservedQuantity());
        body.put("unit_price", item.unitPrice());
        body.put("currency", item.currency());
        body.put("trace_id", traceId);
        body.put("_links", links);
        return ResponseEntity.ok(body);
    }

    @PostMapping("/reserve")
    public ResponseEntity<Map<String, Object>> reserveInventory(
        @RequestBody ReserveRequest payload,
        HttpServletRequest request
    ) {
        String traceId = resolveTraceId(request);
        if (payload == null
            || payload.orderId() == null || payload.orderId().isBlank()
            || payload.sku() == null || payload.sku().isBlank()
            || payload.quantity() == null || payload.quantity() < 1) {
            return ResponseEntity.status(HttpStatus.BAD_REQUEST)
                .body(errorBody("order_id, sku, and quantity >= 1 are required",
                    payload == null ? null : payload.sku(), traceId));
        }

        ReservationOutcome outcome = inventoryService.reserve(
            payload.orderId(), payload.sku(), payload.quantity()
        );
        if (outcome.status() == ReservationStatus.NOT_FOUND) {
            return ResponseEntity.status(HttpStatus.NOT_FOUND)
                .body(errorBody(outcome.errorMessage(), payload.sku(), traceId));
        }
        if (outcome.status() == ReservationStatus.INSUFFICIENT_STOCK) {
            return ResponseEntity.status(HttpStatus.CONFLICT)
                .body(errorBody(outcome.errorMessage(), payload.sku(), traceId));
        }

        Map<String, String> links = new LinkedHashMap<>();
        links.put("self", "./inventory/reserve");
        links.put("item", "./inventory/" + outcome.sku());

        Map<String, Object> body = new LinkedHashMap<>();
        body.put("reservation_id", outcome.reservationId());
        body.put("order_id", outcome.orderId());
        body.put("sku", outcome.sku());
        body.put("quantity", outcome.quantity());
        body.put("remaining_quantity", outcome.remainingQuantity());
        body.put("status", "reserved");
        body.put("trace_id", traceId);
        body.put("_links", links);
        return ResponseEntity.ok(body);
    }

    private static String resolveTraceId(HttpServletRequest request) {
        Object attr = request.getAttribute(TraceContextFilter.TRACE_ID_ATTR);
        return attr == null ? "00000000000000000000000000000000" : attr.toString();
    }

    private static Map<String, Object> errorBody(String error, String sku, String traceId) {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("error", error);
        if (sku != null) {
            body.put("sku", sku);
        }
        body.put("trace_id", traceId);
        return body;
    }

    public record ReserveRequest(
        @JsonProperty("order_id") String orderId,
        @JsonProperty("sku") String sku,
        @JsonProperty("quantity") Integer quantity
    ) {
    }
}
