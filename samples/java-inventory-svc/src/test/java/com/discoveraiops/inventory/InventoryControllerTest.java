package com.discoveraiops.inventory;

import com.discoveraiops.inventory.service.InventoryService;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.autoconfigure.actuate.observability.AutoConfigureObservability;
import org.springframework.boot.test.autoconfigure.web.servlet.AutoConfigureMockMvc;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.boot.test.web.server.LocalManagementPort;
import org.springframework.http.MediaType;
import org.springframework.test.web.servlet.MockMvc;
import org.springframework.web.client.RestClient;

import static org.assertj.core.api.Assertions.assertThat;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

@SpringBootTest(
    webEnvironment = SpringBootTest.WebEnvironment.RANDOM_PORT,
    properties = {
        "app.env=dev",
        "management.server.port=0"
    }
)
@AutoConfigureMockMvc
@AutoConfigureObservability
class InventoryControllerTest {

    @Autowired
    private MockMvc mockMvc;

    @Autowired
    private InventoryService inventoryService;

    @LocalManagementPort
    private int managementPort;

    @BeforeEach
    void resetCatalog() {
        inventoryService.seedDefaults();
    }

    @Test
    void healthAndReadinessEndpointsRespondOk() throws Exception {
        mockMvc.perform(get("/livez"))
            .andExpect(status().isOk())
            .andExpect(jsonPath("$.status").value("ok"))
            .andExpect(jsonPath("$.service").value("java-inventory-svc"))
            .andExpect(jsonPath("$.env").value("dev"));

        mockMvc.perform(get("/readyz"))
            .andExpect(status().isOk())
            .andExpect(jsonPath("$.status").value("ready"))
            .andExpect(jsonPath("$.catalog_items").value(4));
    }

    @Test
    void getInventoryAndReservePropagateTraceparentAndRelativeLinks() throws Exception {
        String expectedTraceId = "4bf92f3577b34da6a3ce929d0e0e4736";
        String traceparent = "00-" + expectedTraceId + "-00f067aa0ba902b7-01";

        mockMvc.perform(get("/inventory/SKU-LAPTOP-01").header("traceparent", traceparent))
            .andExpect(status().isOk())
            .andExpect(jsonPath("$.sku").value("SKU-LAPTOP-01"))
            .andExpect(jsonPath("$.available_quantity").value(50))
            .andExpect(jsonPath("$.trace_id").value(expectedTraceId))
            .andExpect(jsonPath("$._links.self").value("./inventory/SKU-LAPTOP-01"))
            .andExpect(jsonPath("$._links.reserve").value("./inventory/reserve"));

        String reserveJson = """
            {"order_id":"ord-42","sku":"SKU-LAPTOP-01","quantity":2}
            """;
        mockMvc.perform(post("/inventory/reserve")
                .header("traceparent", traceparent)
                .contentType(MediaType.APPLICATION_JSON)
                .content(reserveJson))
            .andExpect(status().isOk())
            .andExpect(jsonPath("$.status").value("reserved"))
            .andExpect(jsonPath("$.remaining_quantity").value(48))
            .andExpect(jsonPath("$.trace_id").value(expectedTraceId))
            .andExpect(jsonPath("$._links.self").value("./inventory/reserve"))
            .andExpect(jsonPath("$._links.item").value("./inventory/SKU-LAPTOP-01"));

        String overReserveJson = """
            {"order_id":"ord-43","sku":"SKU-LAPTOP-01","quantity":999}
            """;
        mockMvc.perform(post("/inventory/reserve")
                .contentType(MediaType.APPLICATION_JSON)
                .content(overReserveJson))
            .andExpect(status().isConflict());
    }

    @Test
    void unknownSkuReturns404() throws Exception {
        mockMvc.perform(get("/inventory/SKU-MISSING"))
            .andExpect(status().isNotFound())
            .andExpect(jsonPath("$.sku").value("SKU-MISSING"));
    }

    @Test
    void managementPortExposesPrometheusAndThreaddump() {
        RestClient client = RestClient.create("http://localhost:" + managementPort);

        String health = client.get().uri("/actuator/health").retrieve().body(String.class);
        assertThat(health).contains("UP");

        String prometheus = client.get().uri("/actuator/prometheus").retrieve().body(String.class);
        assertThat(prometheus).contains("jvm_memory_used_bytes");

        String threaddump = client.get().uri("/actuator/threaddump").retrieve().body(String.class);
        assertThat(threaddump).contains("threads");
    }
}
