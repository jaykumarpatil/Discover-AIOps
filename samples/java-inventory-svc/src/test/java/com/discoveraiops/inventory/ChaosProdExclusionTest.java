package com.discoveraiops.inventory;

import com.discoveraiops.inventory.web.ChaosController;
import com.discoveraiops.inventory.web.OpenApiContractValidationFilter;
import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.autoconfigure.web.servlet.AutoConfigureMockMvc;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.context.ApplicationContext;
import org.springframework.test.web.servlet.MockMvc;

import static org.assertj.core.api.Assertions.assertThat;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.get;
import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

@SpringBootTest(properties = {
    "app.env=prod",
    "management.server.port=0"
})
@AutoConfigureMockMvc
class ChaosProdExclusionTest {

    @Autowired
    private MockMvc mockMvc;

    @Autowired
    private ApplicationContext context;

    @Test
    void chaosControllerAndRuntimeValidatorAreNotRegisteredInProd() {
        assertThat(context.getBeansOfType(ChaosController.class)).isEmpty();
        assertThat(context.getBeansOfType(OpenApiContractValidationFilter.class)).isEmpty();
    }

    @Test
    void allChaosRoutesReturn404InProd() throws Exception {
        String[] paths = {"/chaos/error", "/chaos/500", "/chaos/latency", "/chaos/memory", "/chaos/oom"};
        for (String path : paths) {
            mockMvc.perform(get(path)).andExpect(status().isNotFound());
            mockMvc.perform(post(path)).andExpect(status().isNotFound());
        }
    }
}
