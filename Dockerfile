FROM golang:1.27.5-bookworm AS go

FROM node:22-bookworm AS web
# The editor also compiles its Go WebAssembly runtime.
COPY --from=go /usr/local/go /usr/local/go
ENV PATH="/usr/local/go/bin:${PATH}"
WORKDIR /web
ARG FRONTEND_REV=5b06a8d6bc0ba14ec4acffc66c1b9910780a0ab2
ADD https://github.com/AlekseyLobanov/potampad-frontend.git#${FRONTEND_REV} ./
RUN npm ci && npm run build

FROM go AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /web/dist internal/webui/dist
RUN CGO_ENABLED=0 go build -mod=readonly -tags=potampad_web -trimpath -o /rootfs/potampad ./cmd/potampad && \
    install -d -o 10001 -g 10001 -m 0700 /rootfs/data && \
    install -d -m 1777 /rootfs/tmp

FROM scratch
COPY --from=build /rootfs/ /
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["/potampad"]
CMD ["serve"]
