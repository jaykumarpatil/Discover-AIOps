package com.discoveraiops.inventory;

import org.junit.jupiter.api.Test;
import org.springframework.beans.factory.annotation.Autowired;
import org.springframework.boot.test.autoconfigure.web.servlet.AutoConfigureMockMvc;
import org.springframework.boot.test.context.SpringBootTest;
import org.springframework.test.web.servlet.MockMvc;

import static org.springframework.test.web.servlet.request.MockMvcRequestBuilders.post;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.jsonPath;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.status;

@SpringBootTest(properties = {
    "app.env=stage",
    "management.server.port=0"
})
@AutoConfigureMockMvc
class ChaosNonProdTest {

    @Autowired
    private MockMvc mockMvc;

    @Test
    void chaosRoutesWorkInStage() throws Exception {
        mockMvc.perform(post("/chaos/error"))
            .andExpect(status().isInternalServerError())
            .andExpect(jsonPath("$.chaos").value("error"));

        mockMvc.perform(post("/chaos/latency?ms=5"))
            .andExpect(status().isOk())
            .andExpect(jsonPath("$.injected_ms").value(5));

        mockMvc.perform(post("/chaos/memory?mb=1"))
            .andExpect(status().isOk())
            .andExpect(jsonPath("$.retained_mb").value(1));

        mockMvc.perform(post("/chaos/memory?clear=true"))
            .andExpect(status().isOk())
            .andExpect(jsonPath("$.retained_mb").value(0));
    }
}
