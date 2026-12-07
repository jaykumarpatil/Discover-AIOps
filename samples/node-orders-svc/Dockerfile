# syntax=docker/dockerfile:1.7

FROM node:22-alpine AS builder

WORKDIR /app

COPY package.json package-lock.json* ./
RUN npm ci

COPY tsconfig.json openapi.yaml .aiops.yaml ./
COPY src ./src

RUN npm run build && npm prune --omit=dev

FROM node:22-alpine

ENV NODE_ENV=production
WORKDIR /app

COPY --from=builder --chown=node:node /app/package.json ./package.json
COPY --from=builder --chown=node:node /app/openapi.yaml ./openapi.yaml
COPY --from=builder --chown=node:node /app/.aiops.yaml ./.aiops.yaml
COPY --from=builder --chown=node:node /app/node_modules ./node_modules
COPY --from=builder --chown=node:node /app/dist ./dist

USER 1000:1000

EXPOSE 3001 3002

CMD ["node", "dist/server.js"]
