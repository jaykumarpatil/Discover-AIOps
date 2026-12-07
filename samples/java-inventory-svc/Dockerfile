# syntax=docker/dockerfile:1.7
FROM maven:3.9-eclipse-temurin-21 AS builder

WORKDIR /workspace
COPY pom.xml checkstyle.xml openapi.yaml .aiops.yaml ./
COPY src ./src

RUN mvn -B -DskipTests package

FROM eclipse-temurin:21-jre-alpine AS runtime

RUN addgroup -g 1000 appuser \
    && adduser -D -u 1000 -G appuser appuser

WORKDIR /app
COPY --from=builder --chown=1000:1000 /workspace/target/java-inventory-svc-*.jar /app/app.jar
COPY --from=builder --chown=1000:1000 /workspace/openapi.yaml /app/openapi.yaml
COPY --from=builder --chown=1000:1000 /workspace/.aiops.yaml /app/.aiops.yaml

ENV APP_ENV=prod \
    PORT=8081 \
    ADMIN_PORT=8082 \
    OPENAPI_SPEC_PATH=/app/openapi.yaml \
    JAVA_OPTS="-XX:MaxRAMPercentage=75.0 -XX:+UseG1GC"

USER 1000:1000

EXPOSE 8081 8082

ENTRYPOINT ["sh", "-c", "exec java $JAVA_OPTS -jar /app/app.jar"]
