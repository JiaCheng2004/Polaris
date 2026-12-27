# syntax=docker/dockerfile:1.29.0@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
# check=error=true

# The console on a web server of its own. The operator enters the gateway's address in the
# browser, so the image does not depend on it. Build it from the root of the repository:
#   docker build --file web/console/Dockerfile .

FROM --platform=$BUILDPLATFORM node:26.15.1-alpine@sha256:5f34ae846dc28d3666d2929d94301a3cf79ca946c36f467525ee869dfb171e33 AS build
WORKDIR /src/web/console
COPY web/console/package.json web/console/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci
# The console compiles the TypeScript client from its source.
COPY sdk/typescript/src /src/sdk/typescript/src
COPY web/console ./
RUN npm run build && \
    mkdir -p dist/legal && \
    cp LICENSE NOTICE THIRD_PARTY_NOTICES.txt dist/legal/

FROM nginx:1.30.9-alpine-slim@sha256:2192246648c6f5e77d39051cc572201eca0eb006a4bad0347eeab4768415b682
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_DATE=unknown
LABEL org.opencontainers.image.title="Polaris Console" \
      org.opencontainers.image.description="Administrative console for the Polaris AI gateway" \
      org.opencontainers.image.source="https://github.com/JiaCheng2004/Polaris" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}" \
      org.opencontainers.image.created="${BUILD_DATE}"
# The corrections of Alpine Linux since this image was built. The version of nginx stays.
RUN apk upgrade --no-cache
COPY web/console/nginx.conf /etc/nginx/nginx.conf
COPY --from=build /src/web/console/dist /usr/share/nginx/html
COPY --from=build /src/web/console/dist/legal /usr/share/licenses/polaris
USER 101
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
  CMD ["wget", "-q", "-O", "/dev/null", "http://127.0.0.1:8080/"]
ENTRYPOINT ["nginx"]
CMD ["-g", "daemon off;"]
