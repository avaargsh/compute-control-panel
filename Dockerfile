# Synthetic ccp-demo image.
# Builder pin matches GitHub Go validation (Go 1.27.5, GOTOOLCHAIN=local).
# go.mod requires Go 1.27.0 or newer.
# The runtime process is the loopback-only synthetic demo. It is not a
# production listener and it does not report physical GPU readiness.

FROM golang:1.27.5-bookworm@sha256:d4287285014a0f2664e06158c254c19ac707abbdc2120e66cf6a5b6b6d29ed8f AS build

WORKDIR /src
ENV CGO_ENABLED=0 \
    GOTOOLCHAIN=local

COPY go.mod go.sum ./
RUN test "$(go env GOVERSION)" = go1.27.5 && go mod download && go mod verify

COPY . .
ARG CCP_SOURCE_REVISION=unknown
ARG SOURCE_DATE_EPOCH
# Source identity is supplied by the build caller, not independently attested.
# .git is excluded from the context; do not infer clean source from a label.
RUN set -eu; \
    if [ "$CCP_SOURCE_REVISION" != unknown ]; then \
      printf '%s\n' "$CCP_SOURCE_REVISION" | grep -Eq '^[0-9a-f]{40}$' && [ "${#CCP_SOURCE_REVISION}" -eq 40 ] || { echo 'invalid CCP_SOURCE_REVISION' >&2; exit 1; }; \
    fi; \
    build_date="$(sh scripts/build-date.sh)"; \
    version="$CCP_SOURCE_REVISION"; \
    if [ "$version" = unknown ]; then version=dev; fi; \
    flags="-X github.com/avaargsh/compute-control-panel/internal/buildinfo.Version=$version -X github.com/avaargsh/compute-control-panel/internal/buildinfo.Commit=$CCP_SOURCE_REVISION -X github.com/avaargsh/compute-control-panel/internal/buildinfo.Date=$build_date"; \
    mkdir -p /out; \
    for binary in ccp-demo compute-control-panel migrate kueue-observe; do \
      go build -trimpath -buildvcs=false -ldflags "$flags" -o "/out/$binary" "./cmd/$binary"; \
    done; \
    go build -trimpath -o /out/kueue-provider-smoke ./cmd/kueue-provider-smoke; \
    go build -trimpath -o /out/pd-jobset-provider-smoke ./cmd/pd-jobset-provider-smoke

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab

ARG CCP_SOURCE_REVISION=unknown
LABEL org.opencontainers.image.revision="${CCP_SOURCE_REVISION}"

COPY --from=build --chown=65532:65532 /out/ /usr/local/bin/

USER 65532:65532
WORKDIR /home/nonroot
ENTRYPOINT ["/usr/local/bin/ccp-demo"]
CMD ["-addr", "127.0.0.1:8081"]
