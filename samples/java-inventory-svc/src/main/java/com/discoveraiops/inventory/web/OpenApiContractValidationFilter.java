package com.discoveraiops.inventory.web;

import com.atlassian.oai.validator.OpenApiInteractionValidator;
import com.atlassian.oai.validator.model.Request;
import com.atlassian.oai.validator.model.SimpleResponse;
import com.atlassian.oai.validator.report.ValidationReport;
import com.discoveraiops.inventory.config.AppProperties;
import com.discoveraiops.inventory.config.NonProdCondition;
import io.micrometer.core.instrument.MeterRegistry;
import jakarta.annotation.PreDestroy;
import jakarta.servlet.FilterChain;
import jakarta.servlet.ServletException;
import jakarta.servlet.http.HttpServletRequest;
import jakarta.servlet.http.HttpServletResponse;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.Locale;
import java.util.concurrent.ArrayBlockingQueue;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;
import org.springframework.context.annotation.Conditional;
import org.springframework.stereotype.Component;
import org.springframework.web.filter.OncePerRequestFilter;
import org.springframework.web.util.ContentCachingResponseWrapper;

/**
 * Non-blocking runtime OpenAPI response schema validator for dev/stage.
 * Validates responses asynchronously on a bounded drop-on-full executor and
 * increments aiops_contract_violations_total on drift.
 */
@Component
@Conditional(NonProdCondition.class)
public class OpenApiContractValidationFilter extends OncePerRequestFilter {

    private final AppProperties properties;
    private final MeterRegistry meterRegistry;
    private final OpenApiInteractionValidator validator;
    private final ExecutorService executor;

    public OpenApiContractValidationFilter(AppProperties properties, MeterRegistry meterRegistry) {
        this.properties = properties;
        this.meterRegistry = meterRegistry;
        this.validator = loadValidator(properties.getOpenapiSpecPath());
        this.executor = new ThreadPoolExecutor(
            1,
            2,
            30L,
            TimeUnit.SECONDS,
            new ArrayBlockingQueue<>(256),
            new ThreadPoolExecutor.DiscardPolicy()
        );
    }

    private static OpenApiInteractionValidator loadValidator(String specPath) {
        Path path = Path.of(specPath);
        if (!Files.exists(path)) {
            return null;
        }
        return OpenApiInteractionValidator.createFor(path.toAbsolutePath().toString()).build();
    }

    @Override
    protected boolean shouldNotFilter(HttpServletRequest request) {
        String uri = request.getRequestURI();
        return validator == null
            || uri.startsWith("/chaos")
            || uri.startsWith("/actuator");
    }

    @Override
    protected void doFilterInternal(
        HttpServletRequest request,
        HttpServletResponse response,
        FilterChain filterChain
    ) throws ServletException, IOException {
        ContentCachingResponseWrapper wrapper = new ContentCachingResponseWrapper(response);
        filterChain.doFilter(request, wrapper);

        byte[] content = wrapper.getContentAsByteArray();
        int status = wrapper.getStatus();
        String method = request.getMethod();
        String uri = request.getRequestURI();
        String contentType = wrapper.getContentType();

        // Flush immediately so user traffic is never blocked by OpenAPI schema checks
        wrapper.copyBodyToResponse();

        if (contentType != null && contentType.toLowerCase(Locale.ROOT).contains("application/json")) {
            String body = new String(content, StandardCharsets.UTF_8);
            executor.execute(() -> validateNow(method, uri, status, body));
        }
    }

    public boolean validateNow(String method, String route, int status, String jsonBody) {
        if (validator == null) {
            return true;
        }
        Request.Method oaiMethod;
        try {
            oaiMethod = Request.Method.valueOf(method.toUpperCase(Locale.ROOT));
        } catch (IllegalArgumentException ex) {
            return true;
        }

        SimpleResponse response = SimpleResponse.Builder.status(status)
            .withContentType("application/json")
            .withBody(jsonBody)
            .build();

        ValidationReport report = validator.validateResponse(route, oaiMethod, response);
        if (report.hasErrors()) {
            String reason = report.getMessages().stream()
                .filter(msg -> msg.getLevel() == ValidationReport.Level.ERROR)
                .map(ValidationReport.Message::getKey)
                .findFirst()
                .orElse("schema_mismatch");
            meterRegistry.counter(
                "aiops_contract_violations_total",
                "env", properties.getEnv(),
                "service", properties.getServiceName(),
                "method", method.toUpperCase(Locale.ROOT),
                "route", route,
                "status", Integer.toString(status),
                "reason", reason
            ).increment();
            return false;
        }
        return true;
    }

    @PreDestroy
    public void shutdown() {
        executor.shutdownNow();
    }
}
