# Runbook: Java JVM OOM, GC Pause Storms, Thread Deadlocks & FinOps Sizing

- **Runbook ID**: `RB-JAVA-003`
- **Runtime**: Java `21` / Spring Boot `3.4+` (`samples/java-inventory-svc`)
- **Profiler Source**: `actuator_threaddump` (`http://<pod-ip>:8082/actuator/threaddump` + `/actuator/prometheus`)
- **Primary Symptoms**: `java.lang.OutOfMemoryError: Java heap space` / `Metaspace`, G1GC pause spikes, blocked/deadlocked threads, container OOMKill (`137`), cascading latency in `node-orders-svc` and `go-gateway-svc`

---

## 1. Detection Signals

### VictoriaMetrics PromQL
```promql
# JVM old-gen / heap memory utilization > 85%
sum by (namespace, pod) (jvm_memory_used_bytes{area="heap"})
  / sum by (namespace, pod) (jvm_memory_max_bytes{area="heap"}) > 0.85

# High GC pause time ratio (>10% wall time spent in GC)
rate(jvm_gc_pause_seconds_sum{namespace=~"dev|stage|prod"}[5m]) > 0.10

# Blocked threads indicating lock contention or deadlock
jvm_threads_states_threads{state="blocked", namespace=~"dev|stage|prod"} > 5
```

### Grafana Loki LogQL
```logql
{env="$env", repo="java-inventory-svc", level=~"error|fatal"} |~ "(OutOfMemoryError|Deadlock|HikariPool|TimeoutException)"
```

---

## 2. Automated & Operator Triage Steps

1. **Capture Actuator Thread Dump (`source: "actuator_threaddump"`)**:
   - Trigger `POST /api/v1/repos/{owner}/java-inventory-svc/envs/{env}/profiler/snapshot`.
   - `pkg/telemetry/profiler.go` queries internal management port `:8082/actuator/threaddump` (restricted by `NetworkPolicy` to `aiops` & `observability` namespaces only) and extracts top-20 `RUNNABLE` / `BLOCKED` / `WAITING` threads — **never** execute live `jmap -dump` against serving pods.
   - Check `lockOwnerName` cycles indicating classic Java monitor deadlocks (`BLOCKED` waiting on locks held by each other) or database/connection pool starvation.
2. **Distinguish JVM Heap OOM vs. Container OOMKill**:
   - **JVM Heap OOM (`OutOfMemoryError`)**: Heap hit `-Xmx` while container RSS stayed below K8s memory limit. Inspect `jvm_memory_used_bytes{area="heap"}` and check for unbounded collections, caches, or chaos memory stress in `dev`/`stage`.
   - **Container OOMKill (`Exit 137`)**: Native memory (Metaspace, DirectByteBuffers, thread stacks, JIT code cache) + Heap exceeded K8s container memory limit. Ensure `-XX:MaxRAMPercentage=70.0` (not `90%+`) is configured so native overhead fits inside limits.
3. **Check Downstream Blast Radius**:
   - Because `java-inventory-svc` is a leaf provider called by both `go-gateway-svc` and `node-orders-svc`, confirm Jaeger causal cascade collapse groups upstream timeouts under the single `java-inventory-svc` Root Incident.

---

## 3. Safe Remediation & FinOps Right-Sizing

1. **Immediate Rollback / Stabilization**:
   - `dev`/`stage`: Autonomous rollback allowed on corroborated crash/SLO burn-rate if `touches_migrations == false`.
   - `prod`: Authenticated HITL rollback via `/prod` Confirmation Drawer (`guardrails.AuthorizedAction` + live `resourceVersion`).
2. **JVM Tuning & FinOps Right-Sizing PR**:
   - Trigger `POST /api/v1/repos/{owner}/java-inventory-svc/envs/{env}/finops/rightsize-pr` to generate a GitOps PR aligning K8s `resources.requests`/`limits` and `JAVA_TOOL_OPTIONS` (`-XX:+UseContainerSupport -XX:MaxRAMPercentage=70.0 -XX:+ExitOnOutOfMemoryError`) to P95 `jvm_memory_used_bytes` + `25%` headroom.
   - For deadlocks: enforce canonical lock acquisition ordering, replace synchronized blocks with lock-free structures or bounded `ReentrantLock.tryLock(timeout)`.
   - Verify host-vs-container build parity: `pom.xml` MUST retain `<maven.compiler.release>21</maven.compiler.release>` so Maven compiles Java 21 bytecode cleanly on newer host JDKs.
