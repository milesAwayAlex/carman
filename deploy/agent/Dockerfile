# The agent image: a harness (Claude Code), the memory client, the routines
# an agent can be asked to run, and the script that copies the installation's state out of the cluster.
# The cmem and dispatcher binaries (as NAME-ARCH) and the routines are in the build context
# (scripts/deploy.sh, .github/workflows/images.yml).
#
# BASE is what it is built on: Debian with node. An installation that wants
# its own shell and tools in an interactive agent's pod builds them into an
# image of its own and names it here (scripts/deploy.sh has a setting for it).
# What that image sets in ENV stays, and whatever it puts in
# /usr/local/lib/agent-start.d is run when an interactive agent starts.
# Debian 13 (OpenSSL 3.5), whose TLS clients offer the post-quantum key
# exchange X25519MLKEM768 first (ADR 0110); an installation's
# own base wants the same.
ARG BASE=node:22-trixie-slim
FROM ${BASE}
ARG CLAUDE_CODE_VERSION=2.1.356
# Every pod runs the image's harness (ADR 0173): the warm
# image's, which its job builds from the vendor's channel and the
# installation's minimum (agent.harness.minimumVersion), or, where the warm
# tag holds no build, this copy. It is kept at or above any minimum an
# installation names; the warm job's line says fallback=VERSION when this
# has fallen behind what the warm image carries. The npm package's binary
# is the vendor's native release's, byte for byte.
# The harness is its vendor's, under the vendor's terms, and not this
# project's to hand out: "included" puts the copy in, for an image that
# stays where it was built; "at-start" leaves it out, for one that is
# published.
ARG HARNESS=included
# What an agent that works on code and clusters reaches for besides the harness.
# 2.63 was built with Go 1.22, which has no X25519MLKEM768; this one offers it.
ARG GH_VERSION=2.106.1
ARG KUBECTL_VERSION=1.33.0
ARG TOFU_VERSION=1.10.6
# What writes the nightly copies to the store (backup-state).
ARG RESTIC_VERSION=0.19.1
# What adds the harness to this image in the installation's registry, for
# the warm image (warm-harness, ADR 0041): no daemon, no privilege.
ARG CRANE_VERSION=0.22.1
# Each download is tried again on any error, a name that did not resolve
# included, for about two minutes (1 s, 2 s, ... 64 s apart): the build
# host's resolver can fail while a large download fills its line. Each is
# kept in a file, so that a try again never adds to what a pipe was given.
RUN apt-get update -qq \
 && apt-get install -y -qq --no-install-recommends ca-certificates curl git jq gnupg tmux less vim-tiny procps \
 && get() { curl -fsSL --retry 7 --retry-all-errors --retry-max-time 150 -o "$1" "$2"; } \
 && get /tmp/apt-key.gpg https://packages.cloud.google.com/apt/doc/apt-key.gpg \
 && gpg --dearmor -o /usr/share/keyrings/cloud.google.gpg /tmp/apt-key.gpg \
 && echo "deb [signed-by=/usr/share/keyrings/cloud.google.gpg] https://packages.cloud.google.com/apt cloud-sdk main" > /etc/apt/sources.list.d/google-cloud-sdk.list \
 && apt-get update -qq \
 && apt-get install -y -qq --no-install-recommends python3 google-cloud-cli google-cloud-cli-gke-gcloud-auth-plugin \
 && rm -rf /var/lib/apt/lists/* /usr/lib/google-cloud-sdk/platform/bundledpythonunix \
 && gcloud --version | head -1 && gcloud info --format='value(basic.python_location)' \
 && arch="$(dpkg --print-architecture)" \
 && get /tmp/gh.tar.gz "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_${arch}.tar.gz" \
 && tar -xzf /tmp/gh.tar.gz -C /usr/local/bin --strip-components=2 "gh_${GH_VERSION}_linux_${arch}/bin/gh" \
 && get /usr/local/bin/kubectl "https://dl.k8s.io/release/v${KUBECTL_VERSION}/bin/linux/${arch}/kubectl" \
 && chmod 0755 /usr/local/bin/kubectl && gh --version && kubectl version --client \
 && get /tmp/tofu.tar.gz "https://github.com/opentofu/opentofu/releases/download/v${TOFU_VERSION}/tofu_${TOFU_VERSION}_linux_${arch}.tar.gz" \
 && tar -xzf /tmp/tofu.tar.gz -C /usr/local/bin tofu \
 && tofu version | head -1 \
 && get /tmp/restic.bz2 "https://github.com/restic/restic/releases/download/v${RESTIC_VERSION}/restic_${RESTIC_VERSION}_linux_${arch}.bz2" \
 && python3 -c 'import bz2, sys; sys.stdout.buffer.write(bz2.decompress(sys.stdin.buffer.read()))' < /tmp/restic.bz2 > /usr/local/bin/restic \
 && chmod 0755 /usr/local/bin/restic && restic version \
 && case "$arch" in amd64) crane_arch=x86_64 ;; *) crane_arch="$arch" ;; esac \
 && get /tmp/crane.tar.gz "https://github.com/google/go-containerregistry/releases/download/v${CRANE_VERSION}/go-containerregistry_Linux_${crane_arch}.tar.gz" \
 && tar -xzf /tmp/crane.tar.gz -C /usr/local/bin crane \
 && crane version \
 && rm -f /tmp/apt-key.gpg /tmp/gh.tar.gz /tmp/tofu.tar.gz /tmp/restic.bz2 /tmp/crane.tar.gz \
 && if [ "$HARNESS" = included ]; then npm install -g @anthropic-ai/claude-code@${CLAUDE_CODE_VERSION} && claude --version; fi \
 && { id agent >/dev/null 2>&1 || useradd --uid 10001 --create-home --shell /bin/bash agent; }
ARG TARGETARCH
COPY cmem-${TARGETARCH} /usr/local/bin/cmem
# The dispatcher's client: how an agent records its usage (ADR 0043).
COPY dispatcher-${TARGETARCH} /usr/local/bin/dispatcher
COPY run-routine usage-reading backup-state warm-harness harness-vet agent-session agent-attach agent-resume agent-open agent-definition agent-view agent-wake agent-share child-harness renew-credential oauth-credential codex-credential codex-fetch codex-check /usr/local/bin/
# Codex (ADR 0148): the pinned release codex-fetch fetches and holds to its
# digests, and the sign-in a pod holds in place of one, which names no
# account; the egress proxy puts the real one on (egress.codex).
COPY codex-release /usr/local/lib/codex/release
COPY codex-placeholder.json /usr/local/lib/codex/auth.json
# The release itself, laid in at the build and held to its digests (ADR
# 0148, decision 5): codex, the host it runs the model's commands in and
# its sandbox's bwrap, beside each other as it looks for them; it does not
# update itself. Codex is the vendor's open-source release (Apache-2.0),
# so an image that is published carries it too, whatever HARNESS says.
# The archives are kept between builds in a cache of the builder's
# (CODEX_FETCH_CACHE), not in the image, so a build that failed does not
# fetch again what it had; codex-fetch checks their digests each time. The
# architectures built side by side share it: an archive's name has its digest.
# The settings that are the image's and the platform's hooks, as managed
# configuration, which Codex runs with no trust asked and puts above a
# home's and a command line's; root's, read-only to the agent. The hooks
# are cmem's adapter for Codex (adapters/codex/hooks.json), a copy in the
# image's context, kept equal by a test.
COPY codex-managed-config.toml /etc/codex/managed_config.toml
COPY codex-hooks.json /etc/codex/hooks.json
COPY codex-requirements.toml /etc/codex/requirements.toml
RUN --mount=type=cache,target=/var/cache/codex-fetch chmod 0755 /usr/local/bin/codex-fetch \
 && CODEX_RELEASE=/usr/local/lib/codex/release CODEX_FETCH_ARCH="${TARGETARCH:-$(dpkg --print-architecture)}" CODEX_FETCH_CACHE=/var/cache/codex-fetch codex-fetch /usr/local/lib/codex/bin \
 && chmod -R a+rX,go-w /usr/local/lib/codex /etc/codex && chmod 0644 /etc/codex/managed_config.toml /etc/codex/hooks.json /etc/codex/requirements.toml \
 && ln -s /usr/local/lib/codex/bin/codex /usr/local/bin/codex \
 && codex --version
COPY agent-env /usr/local/lib/agent-env
# The wrapper of a tool of the tool cache (ADR 0123), linked by
# each tool's name at start (agent-env).
COPY agent-tool /usr/local/lib/agent-tool
# The node's build slots (ADR 0133): the wrapper, and each
# heavy command's name linked to it, which agent-env puts first on PATH
# where the installation keeps slots (AGENT_BUILD_SLOTS).
COPY build-slot /usr/local/lib/agent-slot/build-slot
RUN mkdir -p /usr/local/lib/agent-slot/bin \
 && for name in go npm npx pnpm pnpx yarn turbo tsc jest vitest; do ln -s ../build-slot "/usr/local/lib/agent-slot/bin/$name"; done
# notify-owner as the platform hands it on: the installation's, and a
# record of the call (agent-env puts it first where there is one).
COPY notify-owner /usr/local/lib/agent-notify/notify-owner
COPY attention.md /usr/local/lib/agent-attention.md
# The memory hook, which agent-env puts in the harness's settings when an
# agent starts. The same as adapters/claude-code/settings.example.json;
# change one, change the other. An agent that is not doing ordinary work,
# or a harness an agent starts for a trial, sets CMEM_HOOK=off, which
# switches off the dispatcher's hooks too (DISPATCHER_HOOK=off: only those).
COPY settings.json /usr/local/lib/agent-settings.json
# A login shell, such as the one in a tmux window, starts from /etc/profile,
# which sets PATH anew: give it the agent's environment again.
RUN ln -s /usr/local/lib/agent-env /etc/profile.d/agent-env.sh
COPY routines /routines
# What moves a session's volume to the store and back (ADR 0099).
COPY session-tier /usr/local/bin/
RUN chmod 0755 /usr/local/lib/agent-tool /usr/local/lib/agent-slot/build-slot /usr/local/lib/agent-notify/notify-owner /usr/local/bin/cmem /usr/local/bin/dispatcher /usr/local/bin/run-routine /usr/local/bin/usage-reading /usr/local/bin/backup-state /usr/local/bin/warm-harness /usr/local/bin/harness-vet /usr/local/bin/agent-session /usr/local/bin/agent-attach /usr/local/bin/agent-resume /usr/local/bin/agent-open /usr/local/bin/agent-definition /usr/local/bin/agent-view /usr/local/bin/agent-wake /usr/local/bin/child-harness /usr/local/bin/renew-credential /usr/local/bin/oauth-credential /usr/local/bin/codex-credential /usr/local/bin/codex-fetch /usr/local/bin/codex-check && chmod 0644 /usr/local/lib/codex/release /usr/local/lib/codex/auth.json && cmem help > /dev/null
USER 10001
# OpenTofu switches Go's post-quantum key exchange off in its go.mod; this
# switches it on again, for it and every other Go program here, after what
# a base set. A GODEBUG in a pod's environment replaces it whole.
ENV HOME=/home/agent LANG=C.UTF-8 GODEBUG=${GODEBUG:+$GODEBUG,}tlsmlkem=1
ENTRYPOINT ["run-routine"]
