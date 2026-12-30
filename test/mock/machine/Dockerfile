# A pretend server: Ubuntu with sshd, sudo, tmux, and pretend AI programs.
FROM ubuntu:24.04
# Only for a build behind a TLS proxy; without the secret, apt uses its defaults.
ARG APT_PROXY=
RUN --mount=type=secret,id=ca,mode=0444 \
    if [ -n "$APT_PROXY" ]; then \
      sed -i 's|http://|https://|' /etc/apt/sources.list /etc/apt/sources.list.d/*.sources 2>/dev/null; \
      set -- -o Acquire::https::Proxy="$APT_PROXY" -o Acquire::https::CaInfo=/run/secrets/ca; \
    fi; \
    apt-get "$@" update && \
    DEBIAN_FRONTEND=noninteractive apt-get "$@" install -y --no-install-recommends \
      openssh-server sudo curl ca-certificates tmux procps less git && \
    rm -rf /var/lib/apt/lists/*
COPY codex claude /usr/local/bin/
RUN mkdir -p /run/sshd && printf 'ListenAddress 127.0.0.1\n' > /etc/ssh/sshd_config.d/99-uji.conf
CMD ["sh", "-c", "echo \"Port ${SSH_PORT:-2222}\" >> /etc/ssh/sshd_config.d/99-uji.conf && exec /usr/sbin/sshd -D -e"]
