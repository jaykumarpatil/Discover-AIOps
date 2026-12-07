package com.discoveraiops.inventory.web;

import com.discoveraiops.inventory.config.AppProperties;
import com.discoveraiops.inventory.service.InventoryService;
import java.util.LinkedHashMap;
import java.util.Map;
import org.springframework.web.bind.annotation.GetMapping;
import org.springframework.web.bind.annotation.RestController;

@RestController
public class HealthController {

    private final AppProperties properties;
    private final InventoryService inventoryService;

    public HealthController(AppProperties properties, InventoryService inventoryService) {
        this.properties = properties;
        this.inventoryService = inventoryService;
    }

    @GetMapping("/livez")
    public Map<String, Object> livez() {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("status", "ok");
        body.put("service", properties.getServiceName());
        body.put("env", properties.getEnv());
        return body;
    }

    @GetMapping("/readyz")
    public Map<String, Object> readyz() {
        Map<String, Object> body = new LinkedHashMap<>();
        body.put("status", "ready");
        body.put("service", properties.getServiceName());
        body.put("env", properties.getEnv());
        body.put("catalog_items", inventoryService.catalogSize());
        return body;
    }
}
