import { buildApps } from "./app.js";
import { isProdEnv, loadConfig } from "./config.js";
import { initTelemetry } from "./telemetry.js";

async function main(): Promise<void> {
  const cfg = loadConfig();
  const shutdownTelemetry = initTelemetry(cfg.serviceName, cfg.appEnv, cfg.otlpEndpoint);
  const apps = buildApps(cfg);

  const shutdown = async (signal: string) => {
    console.log(JSON.stringify({ level: "info", msg: "shutting down", signal }));
    await apps.close();
    await shutdownTelemetry();
    process.exit(0);
  };

  process.on("SIGINT", () => void shutdown("SIGINT"));
  process.on("SIGTERM", () => void shutdown("SIGTERM"));

  await apps.publicApp.listen({ host: cfg.host, port: cfg.port });
  await apps.adminApp.listen({ host: cfg.host, port: cfg.adminPort });

  console.log(
    JSON.stringify({
      level: "info",
      msg: "node-orders-svc started",
      env: cfg.appEnv,
      port: cfg.port,
      admin_port: cfg.adminPort,
      chaos_enabled: !isProdEnv(cfg)
    })
  );
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
