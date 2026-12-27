# syntax=docker/dockerfile:1.29.0@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
# check=error=true

# The gateway. With --target console, the gateway with the administrative console in it.

FROM --platform=$BUILDPLATFORM node:26.15.1-alpine@sha256:5f34ae846dc28d3666d2929d94301a3cf79ca946c36f467525ee869dfb171e33 AS console-pages
WORKDIR /src/web/console
COPY web/console/package.json web/console/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci
# The console compiles the TypeScript client from its source.
COPY sdk/typescript/src /src/sdk/typescript/src
COPY web/console ./
RUN npm run build && \
    mkdir -p dist/legal && \
    cp LICENSE NOTICE THIRD_PARTY_NOTICES.txt dist/legal/

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS source
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_DATE=unknown
ARG SOURCE_DATE_EPOCH=0
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download
COPY . .

FROM source AS gateway
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath \
      -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.buildDate=${BUILD_DATE}" \
      -o /out/polaris ./cmd/polaris && \
    touch -d "@${SOURCE_DATE_EPOCH}" /out/polaris

FROM source AS gateway-with-console
COPY --from=console-pages /src/web/console/dist/ ./internal/console/dist/
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -tags console \
      -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.buildDate=${BUILD_DATE}" \
      -o /out/polaris ./cmd/polaris && \
    touch -d "@${SOURCE_DATE_EPOCH}" /out/polaris

# The files that both images have in common.
FROM source AS files
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    mkdir -p /files/etc/polaris /files/app/config /files/usr/share/licenses /files/var/lib/polaris/files && \
    cp -R config/providers config/routing config/polaris.example.yaml /files/etc/polaris/ && \
    cp deployments/polaris.edge.yaml /files/etc/polaris/polaris.yaml && \
    cp -R config/provider-manifests /files/app/config/ && \
    ./scripts/license-bundle.sh /files/usr/share/licenses/polaris && \
    find /files -exec touch -d "@${SOURCE_DATE_EPOCH}" {} +

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5 AS runtime
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_DATE=unknown
LABEL org.opencontainers.image.title="Polaris" \
      org.opencontainers.image.description="Self-hosted, project-scoped multimodal AI gateway" \
      org.opencontainers.image.source="https://github.com/JiaCheng2004/Polaris" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}" \
      org.opencontainers.image.created="${BUILD_DATE}"
WORKDIR /app
ENV POLARIS_CONFIG=/etc/polaris/polaris.yaml
COPY --from=files /files/app /app
COPY --from=files /files/etc/polaris /etc/polaris
COPY --from=files /files/usr/share/licenses /usr/share/licenses
# The process may write nowhere else.
COPY --from=files --chown=nonroot:nonroot /files/var/lib/polaris /var/lib/polaris
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=5s --start-period=15s --retries=6 \
  CMD ["/usr/local/bin/polaris", "--healthcheck"]
ENTRYPOINT ["/usr/local/bin/polaris"]

FROM runtime AS console
LABEL org.opencontainers.image.title="Polaris with console"
COPY --from=gateway-with-console /out/polaris /usr/local/bin/polaris
COPY --from=console-pages /src/web/console/dist/legal /usr/share/licenses/polaris/console
EXPOSE 8081
CMD ["--console"]

# The last stage is what a build without --target makes.
FROM runtime AS polaris
COPY --from=gateway /out/polaris /usr/local/bin/polaris
