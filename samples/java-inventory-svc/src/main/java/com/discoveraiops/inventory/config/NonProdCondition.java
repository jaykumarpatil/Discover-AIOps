package com.discoveraiops.inventory.config;

import org.springframework.context.annotation.Condition;
import org.springframework.context.annotation.ConditionContext;
import org.springframework.core.env.Environment;
import org.springframework.core.type.AnnotatedTypeMetadata;

/**
 * Layer 2 3-Layer prod Chaos Exclusion: prevents chaos endpoints and dev/stage
 * runtime validators from being registered when APP_ENV == "prod".
 */
public class NonProdCondition implements Condition {

    @Override
    public boolean matches(ConditionContext context, AnnotatedTypeMetadata metadata) {
        Environment environment = context.getEnvironment();
        String env = environment.getProperty("app.env");
        if (env == null || env.isBlank()) {
            env = environment.getProperty("APP_ENV", "dev");
        }
        return !"prod".equalsIgnoreCase(env.trim());
    }
}
