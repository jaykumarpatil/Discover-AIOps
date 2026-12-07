package com.discoveraiops.inventory;

import com.atlassian.oai.validator.OpenApiInteractionValidator;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.List;
import java.util.Map;
import java.util.Set;
import org.junit.jupiter.api.Test;
import org.yaml.snakeyaml.Yaml;

import static org.assertj.core.api.Assertions.assertThat;

class ContractSpecVerificationTest {

    private static final Set<String> FORBIDDEN_OPENAPI_KEYS = Set.of(
        "$dynamicRef", "$dynamicAnchor", "pathItems"
    );

    @Test
    @SuppressWarnings("unchecked")
    void aiopsYamlMatchesCanonicalSchema() throws Exception {
        Path aiopsPath = Path.of(".aiops.yaml");
        assertThat(aiopsPath).exists();

        Map<String, Object> doc = new Yaml().load(Files.readString(aiopsPath));
        assertThat(doc.get("apiVersion")).isEqualTo("aiops.io/v1alpha1");

        Map<String, Object> service = (Map<String, Object>) doc.get("service");
        assertThat(service).isNotNull();
        assertThat(service.get("name")).isEqualTo("java-inventory-svc");
        assertThat(service.get("language")).isEqualTo("java");
        assertThat(service.get("port")).isEqualTo(8081);
        assertThat(service.get("admin_port")).isEqualTo(8082);
        assertThat(service.get("profiler_source")).isEqualTo("actuator_threaddump");
        assertThat(service.get("timeout_ms")).isNotNull();

        List<Object> deps = (List<Object>) doc.get("dependencies");
        assertThat(deps).isEmpty();

        Map<String, Object> slo = (Map<String, Object>) doc.get("slo");
        assertThat(slo).containsKeys("availability_target", "p99_latency_ms");

        Map<String, Object> migrations = (Map<String, Object>) doc.get("migrations");
        assertThat(migrations).containsKeys("paths", "rollback_policy");
    }

    @Test
    @SuppressWarnings("unchecked")
    void openApiYamlIsKinOpenApiSafeAndValid() throws Exception {
        Path specPath = Path.of("openapi.yaml");
        assertThat(specPath).exists();

        Map<String, Object> spec = new Yaml().load(Files.readString(specPath));
        String version = String.valueOf(spec.get("openapi"));
        assertThat(version.startsWith("3.0.") || version.startsWith("3.1.")).isTrue();
        assertNoForbiddenKeys(spec);

        List<Map<String, Object>> servers = (List<Map<String, Object>>) spec.get("servers");
        assertThat(servers).isNotEmpty();
        for (Map<String, Object> server : servers) {
            String url = String.valueOf(server.get("url"));
            assertThat(url).doesNotStartWith("http://");
            assertThat(url).doesNotStartWith("https://");
            assertThat(url).doesNotStartWith("/");
        }

        Map<String, Object> paths = (Map<String, Object>) spec.get("paths");
        assertThat(paths).containsKeys("/livez", "/readyz", "/inventory/{sku}", "/inventory/reserve");

        OpenApiInteractionValidator validator = OpenApiInteractionValidator
            .createFor(specPath.toAbsolutePath().toString())
            .build();
        assertThat(validator).isNotNull();
    }

    @Test
    @SuppressWarnings("unchecked")
    void prodManifestEnforcesTelepresenceDisabledNonRootAndNoHardcodedDomain() throws Exception {
        Path prodDeploy = Path.of("k8s/prod/deployment.yaml");
        assertThat(prodDeploy).exists();

        String raw = Files.readString(prodDeploy);
        assertThat(raw).doesNotContain("demo.test");

        Map<String, Object> doc = new Yaml().load(raw);
        Map<String, Object> spec = (Map<String, Object>) doc.get("spec");
        Map<String, Object> template = (Map<String, Object>) spec.get("template");
        Map<String, Object> metadata = (Map<String, Object>) template.get("metadata");
        Map<String, Object> annotations = (Map<String, Object>) metadata.get("annotations");
        assertThat(annotations.get("telepresence.getambassador.io/inject-traffic-agent"))
            .isEqualTo("disabled");

        Map<String, Object> podSpec = (Map<String, Object>) template.get("spec");
        Map<String, Object> secCtx = (Map<String, Object>) podSpec.get("securityContext");
        assertThat(secCtx.get("runAsNonRoot")).isEqualTo(Boolean.TRUE);
    }

    @Test
    void pomXmlEnforcesJava21CompilerRelease() throws Exception {
        String pom = Files.readString(Path.of("pom.xml"));
        assertThat(pom).contains("<maven.compiler.release>21</maven.compiler.release>");
    }

    @SuppressWarnings("unchecked")
    private static void assertNoForbiddenKeys(Object node) {
        if (node instanceof Map<?, ?> map) {
            for (Map.Entry<?, ?> entry : map.entrySet()) {
                String key = String.valueOf(entry.getKey());
                assertThat(FORBIDDEN_OPENAPI_KEYS).doesNotContain(key);
                assertNoForbiddenKeys(entry.getValue());
            }
        } else if (node instanceof List<?> list) {
            for (Object item : list) {
                assertNoForbiddenKeys(item);
            }
        }
    }
}
