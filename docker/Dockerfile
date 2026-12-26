FROM golang:1.25-trixie AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
RUN CGO_ENABLED=0 GOTOOLCHAIN=local go build -trimpath -ldflags='-s -w' -o /out/flow ./cmd/flow

FROM debian:trixie-slim AS base
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      autoconf bison build-essential ca-certificates curl file git jq less \
      libffi-dev libgmp-dev libreadline-dev libssl-dev libyaml-dev \
      neovim openssl patch pkg-config procps python3 rustc sudo tmux unzip \
      util-linux xz-utils zlib1g-dev \
 && rm -rf /var/lib/apt/lists/*

ARG CLAUDE_VERSION=2.1.358
ARG CLAUDE_SHA256_AMD64=b4867406bbf4053e627d466a46dde08b509962e4f0cd240deefc08ed440617d5
ARG CLAUDE_SHA256_ARM64=8e28298e689f84b8fbe66f09ecf9acade601a50383a2bf4631bb33dd1c21c401
ARG MISE_VERSION=2026.12.17
ARG MISE_SHA256_AMD64=ac8c8d3859655706a4c3961d36371f81f6fed945150c87162c17050894783db8
ARG MISE_SHA256_ARM64=c1a0fa92aa8002c79511d26115eefe2663451b315323ba7107631e388d30f9ec
ARG GH_VERSION=2.108.0
ARG GH_SHA256_AMD64=09e70fd99387e52be0194131aafbac111d3404970ccc0a936f77654bba5f691e
ARG GH_SHA256_ARM64=46bb1b078dc84ce817b6a14dc1eeb3e1d7c7e6c16f61a84b73ed8a2f4466df02
RUN set -eu; \
    case "$(dpkg --print-architecture)" in \
      amd64) short=x64 claude=$CLAUDE_SHA256_AMD64 mise=$MISE_SHA256_AMD64 gh=$GH_SHA256_AMD64 ;; \
      arm64) short=arm64 claude=$CLAUDE_SHA256_ARM64 mise=$MISE_SHA256_ARM64 gh=$GH_SHA256_ARM64 ;; \
      *) echo "unsupported architecture" >&2; exit 1 ;; \
    esac; \
    arch=$(dpkg --print-architecture); cd /tmp; \
    get() { curl -fsSL --retry 3 --connect-timeout 20 --speed-limit 1024 --speed-time 30 -o "$1" "$2"; echo "$3  $1" | sha256sum -c -; }; \
    get claude "https://downloads.claude.ai/claude-code-releases/$CLAUDE_VERSION/linux-$short/claude" "$claude"; \
    get mise "https://github.com/jdx/mise/releases/download/v$MISE_VERSION/mise-v$MISE_VERSION-linux-$short" "$mise"; \
    get gh.tar.gz "https://github.com/cli/cli/releases/download/v$GH_VERSION/gh_${GH_VERSION}_linux_$arch.tar.gz" "$gh"; \
    tar -xzf gh.tar.gz --strip-components=2 "gh_${GH_VERSION}_linux_$arch/bin/gh"; \
    install -o root -g root -m 0755 claude mise gh /usr/local/bin/; \
    rm -f claude mise gh gh.tar.gz

COPY docker/sudoers /etc/sudoers.d/flow
RUN set -eu; \
    chmod 0440 /etc/sudoers.d/flow; visudo -c; \
    groupadd -g 2000 flow-agents; \
    groupadd -g 1000 flow; \
    useradd -M -u 1000 -g flow -d /home/flow -s /bin/bash flow; \
    groupadd -g 1500 flow-tools; \
    useradd -M -u 1500 -g flow-tools -d /opt/flow-tools -s /usr/sbin/nologin flow-tools; \
    mkdir -m 0755 /tasks; \
    for n in $(seq -w 1 32); do \
      groupadd -g "20$n" "agent-$n"; \
      useradd -M -u "20$n" -g "agent-$n" -G flow-agents -d "/tasks/$n" -s /bin/bash "agent-$n"; \
      install -d -o root -g "agent-$n" -m 0770 "/tasks/$n"; \
    done; \
    install -d -o flow -g flow -m 0700 /home/flow /home/flow/.tmux /var/lib/flow; \
    install -d -o flow-tools -g flow-tools -m 0755 /opt/flow-tools; \
    find / -xdev -type f -perm /6000 ! -path /usr/bin/sudo -exec chmod ug-s {} +; \
    echo 1 >/etc/flow-image

ENV LANG=C.UTF-8 DISABLE_AUTOUPDATER=1 TMUX_TMPDIR=/home/flow/.tmux
WORKDIR /home/flow
USER flow
CMD ["sleep", "infinity"]

FROM base
COPY --from=build /out/flow /usr/local/bin/flow
