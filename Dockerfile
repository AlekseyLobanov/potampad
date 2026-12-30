FROM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS go

FROM node:22-bookworm@sha256:9e8b1147e80ab337b0f2f41bfac690fea276ca07260da6131096cee403152d63 AS web
COPY --from=go /usr/local/go /usr/local/go
ENV PATH="/usr/local/go/bin:${PATH}" GOTOOLCHAIN=local
WORKDIR /web
COPY --from=frontend package.json package-lock.json ./
RUN npm ci
COPY --from=frontend . .
ARG FRONTEND_BUILD_HASH
ARG BACKEND_BUILD_HASH
ARG POTAMPAD_BUILD_VERSION
RUN VITE_FRONTEND_BUILD_HASH="$FRONTEND_BUILD_HASH" VITE_BACKEND_BUILD_HASH="$BACKEND_BUILD_HASH" VITE_APP_VERSION="$POTAMPAD_BUILD_VERSION" npm run build

FROM go AS build
ENV GOTOOLCHAIN=local
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /web/dist internal/webui/dist
ARG FRONTEND_BUILD_HASH
ARG BACKEND_BUILD_HASH
ARG POTAMPAD_BUILD_VERSION
RUN CGO_ENABLED=0 sh scripts/build.sh go build -mod=readonly -tags=potampad_web -trimpath -o /rootfs/potampad && \
    install -d -o 10001 -g 10001 -m 0700 /rootfs/data && \
    install -d -m 1777 /rootfs/tmp

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /rootfs/ /
ARG FRONTEND_BUILD_HASH
ARG BACKEND_BUILD_HASH
ARG POTAMPAD_BUILD_VERSION
LABEL org.opencontainers.image.source="https://github.com/AlekseyLobanov/potampad" \
      org.opencontainers.image.revision="$BACKEND_BUILD_HASH" \
      org.opencontainers.image.version="$POTAMPAD_BUILD_VERSION" \
      io.potampad.frontend.revision="$FRONTEND_BUILD_HASH"
USER 10001:10001
WORKDIR /data
ENV POTAMPAD_DATABASE_SQLITE_PATH=/data/potampad.db
EXPOSE 8080
ENTRYPOINT ["/potampad"]
CMD ["serve"]
