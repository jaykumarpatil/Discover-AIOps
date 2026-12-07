package com.discoveraiops.inventory.service;

import java.math.BigDecimal;
import java.util.Map;
import java.util.Optional;
import java.util.UUID;
import java.util.concurrent.ConcurrentHashMap;
import org.springframework.stereotype.Service;

@Service
public class InventoryService {

    private final Map<String, InventoryItem> catalog = new ConcurrentHashMap<>();

    public InventoryService() {
        seedDefaults();
    }

    public final void seedDefaults() {
        catalog.clear();
        catalog.put("SKU-LAPTOP-01", new InventoryItem(
            "SKU-LAPTOP-01", "Developer Workstation Laptop", 50, 0, new BigDecimal("1499.00"), "USD"
        ));
        catalog.put("SKU-KEYBOARD-01", new InventoryItem(
            "SKU-KEYBOARD-01", "Mechanical Keyboard", 120, 0, new BigDecimal("149.50"), "USD"
        ));
        catalog.put("SKU-MONITOR-01", new InventoryItem(
            "SKU-MONITOR-01", "32-inch 4K Display", 35, 0, new BigDecimal("699.00"), "USD"
        ));
        catalog.put("SKU-BOOK-01", new InventoryItem(
            "SKU-BOOK-01", "Distributed Systems Field Guide", 200, 0, new BigDecimal("49.99"), "USD"
        ));
    }

    public int catalogSize() {
        return catalog.size();
    }

    public Optional<InventorySnapshot> findBySku(String sku) {
        InventoryItem item = catalog.get(sku);
        if (item == null) {
            return Optional.empty();
        }
        return Optional.of(item.snapshot());
    }

    public ReservationOutcome reserve(String orderId, String sku, int quantity) {
        InventoryItem item = catalog.get(sku);
        if (item == null) {
            return ReservationOutcome.notFound(sku);
        }
        synchronized (item) {
            if (item.availableQuantity < quantity) {
                return ReservationOutcome.insufficientStock(sku, item.availableQuantity);
            }
            item.availableQuantity -= quantity;
            item.reservedQuantity += quantity;
            String reservationId = "res-" + UUID.randomUUID().toString().substring(0, 8);
            return ReservationOutcome.reserved(
                reservationId, orderId, sku, quantity, item.availableQuantity
            );
        }
    }

    public record InventorySnapshot(
        String sku,
        String name,
        int availableQuantity,
        int reservedQuantity,
        BigDecimal unitPrice,
        String currency
    ) {
    }

    public enum ReservationStatus {
        RESERVED,
        NOT_FOUND,
        INSUFFICIENT_STOCK
    }

    public record ReservationOutcome(
        ReservationStatus status,
        String reservationId,
        String orderId,
        String sku,
        int quantity,
        int remainingQuantity,
        String errorMessage
    ) {
        public static ReservationOutcome reserved(
            String reservationId,
            String orderId,
            String sku,
            int quantity,
            int remainingQuantity
        ) {
            return new ReservationOutcome(
                ReservationStatus.RESERVED,
                reservationId,
                orderId,
                sku,
                quantity,
                remainingQuantity,
                null
            );
        }

        public static ReservationOutcome notFound(String sku) {
            return new ReservationOutcome(
                ReservationStatus.NOT_FOUND,
                null,
                null,
                sku,
                0,
                0,
                "SKU not found: " + sku
            );
        }

        public static ReservationOutcome insufficientStock(String sku, int available) {
            return new ReservationOutcome(
                ReservationStatus.INSUFFICIENT_STOCK,
                null,
                null,
                sku,
                0,
                available,
                "Insufficient stock for SKU " + sku + "; available=" + available
            );
        }
    }

    private static final class InventoryItem {
        private final String sku;
        private final String name;
        private int availableQuantity;
        private int reservedQuantity;
        private final BigDecimal unitPrice;
        private final String currency;

        private InventoryItem(
            String sku,
            String name,
            int availableQuantity,
            int reservedQuantity,
            BigDecimal unitPrice,
            String currency
        ) {
            this.sku = sku;
            this.name = name;
            this.availableQuantity = availableQuantity;
            this.reservedQuantity = reservedQuantity;
            this.unitPrice = unitPrice;
            this.currency = currency;
        }

        private synchronized InventorySnapshot snapshot() {
            return new InventorySnapshot(
                sku, name, availableQuantity, reservedQuantity, unitPrice, currency
            );
        }
    }
}
