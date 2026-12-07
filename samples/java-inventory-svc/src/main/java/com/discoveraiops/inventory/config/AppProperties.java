package com.discoveraiops.inventory.config;

import org.springframework.boot.context.properties.ConfigurationProperties;
import org.springframework.stereotype.Component;

@Component
@ConfigurationProperties(prefix = "app")
public class AppProperties {

    private String env = "dev";
    private String serviceName = "java-inventory-svc";
    private String openapiSpecPath = "openapi.yaml";

    public String getEnv() {
        return env;
    }

    public void setEnv(String env) {
        this.env = env;
    }

    public String getServiceName() {
        return serviceName;
    }

    public void setServiceName(String serviceName) {
        this.serviceName = serviceName;
    }

    public String getOpenapiSpecPath() {
        return openapiSpecPath;
    }

    public void setOpenapiSpecPath(String openapiSpecPath) {
        this.openapiSpecPath = openapiSpecPath;
    }

    public boolean isProd() {
        return env != null && "prod".equalsIgnoreCase(env.trim());
    }
}
