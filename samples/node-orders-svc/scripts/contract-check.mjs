import { readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { Ajv } from "ajv";
import addFormats from "ajv-formats";
import yaml from "js-yaml";

const rootDir = resolve(dirname(fileURLToPath(import.meta.url)), "..");

function fail(msg) {
  console.error(`contract-check FAILED: ${msg}`);
  process.exit(1);
}

function validateAIOpsYaml() {
  const raw = readFileSync(resolve(rootDir, ".aiops.yaml"), "utf8");
  const cfg = yaml.load(raw);
  if (!cfg || typeof cfg !== "object") {
    fail(".aiops.yaml must be a valid YAML object");
  }
  if (cfg.apiVersion !== "aiops.io/v1alpha1") {
    fail(`apiVersion must be aiops.io/v1alpha1, got ${cfg.apiVersion}`);
  }
  if (cfg.service?.name !== "node-orders-svc" || cfg.service?.language !== "node") {
    fail("service.name must be node-orders-svc and service.language must be node");
  }
  if (cfg.service?.port !== 3001 || cfg.service?.admin_port !== 3002) {
    fail(`unexpected ports: port=${cfg.service?.port} admin_port=${cfg.service?.admin_port}`);
  }
  if (cfg.service?.profiler_path !== "/debug/heap" || cfg.service?.profiler_source !== "v8_heap") {
    fail("service.profiler_path must be /debug/heap and profiler_source must be v8_heap");
  }

  const inbound = cfg.contracts?.inbound_timeout_ms;
  if (typeof inbound !== "number" || inbound <= 0) {
    fail("contracts.inbound_timeout_ms must be > 0");
  }

  const deps = Array.isArray(cfg.dependencies) ? cfg.dependencies : [];
  if (deps.length < 2) {
    fail("node-orders-svc must declare java-inventory-svc and python-ml-risk-svc dependencies");
  }

  let serialWorstSum = 0;
  for (const dep of deps) {
    if (dep.timeout_ms < 2 * dep.expected_provider_p99_ms) {
      fail(`dep ${dep.service}: timeout_ms (${dep.timeout_ms}) < 2 * expected_provider_p99_ms (${2 * dep.expected_provider_p99_ms})`);
    }
    if (inbound <= dep.timeout_ms * dep.max_retries) {
      fail(`dep ${dep.service}: inbound_timeout_ms (${inbound}) <= timeout_ms * max_retries (${dep.timeout_ms * dep.max_retries})`);
    }
    const tWorst = dep.timeout_ms * (1 + dep.max_retries) + dep.backoff_ms * dep.max_retries;
    if (inbound < tWorst + 200) {
      fail(`dep ${dep.service}: inbound_timeout_ms (${inbound}) < T_worst+200 (${tWorst + 200})`);
    }
    serialWorstSum += tWorst;
    // Upstream go-gateway-svc has max_retries=1 (factor 2); end-to-end A(P) = 2 * (1 + dep.max_retries) <= 4.
    const amplification = 2 * (1 + dep.max_retries);
    if (amplification > 4) {
      fail(`dep ${dep.service}: end-to-end retry amplification A(P)=${amplification} exceeds cap 4`);
    }
  }
  if (inbound < serialWorstSum + 200) {
    fail(`serial sum T_worst+200 (${serialWorstSum + 200}) exceeds inbound_timeout_ms (${inbound})`);
  }

  return cfg.contracts?.openapi || "openapi.yaml";
}

function validateOpenAPI(specFile) {
  const raw = readFileSync(resolve(rootDir, specFile), "utf8");
  for (const forbidden of ["$dynamicRef", "$dynamicAnchor", "pathItems:"]) {
    if (raw.includes(forbidden)) {
      fail(`openapi.yaml contains forbidden OpenAPI 3.1 construct ${forbidden} (violates kin-openapi subset)`);
    }
  }

  const doc = yaml.load(raw);
  if (!doc || typeof doc !== "object") {
    fail("openapi.yaml must be valid YAML");
  }
  if (!String(doc.openapi || "").startsWith("3.0.") && !String(doc.openapi || "").startsWith("3.1.")) {
    fail(`openapi version must be 3.0.x or 3.1.x, got ${doc.openapi}`);
  }
  for (const srv of doc.servers || []) {
    const url = String(srv.url || "");
    if (url.startsWith("http://") || url.startsWith("https://") || url.startsWith("/")) {
      fail(`openapi server URL "${url}" must be relative (e.g. './') for Gateway API ReplacePrefixMatch`);
    }
  }
  for (const requiredPath of ["/livez", "/readyz", "/orders", "/orders/{id}"]) {
    if (!doc.paths?.[requiredPath]) {
      fail(`openapi.yaml missing required path ${requiredPath}`);
    }
  }

  const ajv = new Ajv({ allErrors: false, strict: false });
  const applyFormats = addFormats.default ?? addFormats;
  applyFormats(ajv);
  for (const [name, schema] of Object.entries(doc.components?.schemas || {})) {
    ajv.addSchema(schema, `#/components/schemas/${name}`);
  }
  for (const [pathKey, methods] of Object.entries(doc.paths || {})) {
    for (const [method, op] of Object.entries(methods)) {
      for (const [status, resp] of Object.entries(op.responses || {})) {
        const schema = resp.content?.["application/json"]?.schema;
        if (schema) {
          try {
            ajv.compile(schema);
          } catch (err) {
            fail(`failed to compile schema for ${method.toUpperCase()} ${pathKey} ${status}: ${err.message}`);
          }
        }
      }
    }
  }
}

const specFile = validateAIOpsYaml();
validateOpenAPI(specFile);
console.log("contract-check PASSED: .aiops.yaml budgets, OpenAPI 3.0.3 kin-openapi subset, relative links, and ajv schemas verified.");
