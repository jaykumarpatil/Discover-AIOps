package com.discoveraiops.inventory;

import com.discoveraiops.inventory.config.AppProperties;
import com.discoveraiops.inventory.web.OpenApiContractValidationFilter;
import io.micrometer.core.instrument.Counter;
import io.micrometer.core.instrument.simple.SimpleMeterRegistry;
import org.junit.jupiter.api.Test;

import static org.assertj.core.api.Assertions.assertThat;

class ContractValidationFilterTest {

    @Test
    void validResponseProducesZeroViolationsAndDriftIncrementsCounter() {
        AppProperties properties = new AppProperties();
        properties.setEnv("stage");
        properties.setServiceName("java-inventory-svc");
        properties.setOpenapiSpecPath("openapi.yaml");

        SimpleMeterRegistry registry = new SimpleMeterRegistry();
        OpenApiContractValidationFilter filter = new OpenApiContractValidationFilter(properties, registry);
        try {
            String validBody = """
                {
                  "status": "ok",
                  "service": "java-inventory-svc",
                  "env": "stage"
                }
                """;
            assertThat(filter.validateNow("GET", "/livez", 200, validBody)).isTrue();
            assertThat(registry.find("aiops_contract_violations_total").counters()).isEmpty();

            String driftedBody = """
                {
                  "sku": "SKU-LAPTOP-01"
                }
                """;
            assertThat(filter.validateNow("GET", "/inventory/SKU-LAPTOP-01", 200, driftedBody)).isFalse();

            Counter counter = registry.find("aiops_contract_violations_total").counter();
            assertThat(counter).isNotNull();
            assertThat(counter.count()).isEqualTo(1.0);
        } finally {
            filter.shutdown();
        }
    }
}
