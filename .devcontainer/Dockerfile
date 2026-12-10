FROM mcr.microsoft.com/devcontainers/go:2.3.7-1.27-trixie

ENV DEBIAN_FRONTEND=noninteractive
ENV NODE_VERSION=24.22.3
# renovate: datasource=npm depName=renovate versioning=npm
ENV RENOVATE_VERSION="44.264.1"
# renovate: datasource=npm depName=@openai/codex versioning=npm
ENV CODEX_VERSION="0.174.0"
# renovate: datasource=npm depName=@anthropic-ai/claude-code versioning=npm
ENV CLAUDE_CODE_VERSION="2.1.337"
# renovate: datasource=npm depName=azure-functions-core-tools versioning=npm
ENV AZURE_FUNCTIONS_CORE_TOOLS_VERSION="4.17.0"
# renovate: datasource=custom.powershell-linux-x64 depName=PowerShell/PowerShell versioning=semver
ENV POWERSHELL_VERSION="7.7.0"
ENV POWERSHELL_SHA256_X64="c89d9c682d2c403dfe726f3df948e359675235a5bd6fab535776de69729ca0cb"
# renovate: datasource=custom.powershell-linux-arm64 depName=PowerShell/PowerShell version=7.7.0 versioning=semver
ENV POWERSHELL_SHA256_ARM64="e59c89776eaa59790d44b3edd14277435225ab08b6e7603763101b89de83d935"
# renovate: datasource=custom.terragrunt-linux-amd64 depName=gruntwork-io/terragrunt versioning=semver
ENV TERRAGRUNT_VERSION="1.1.6"
ENV TERRAGRUNT_SHA256_AMD64="d75a80bb264758ba00dabcb17f4b507fcdab4ca90d9e41f96750df036bf69b04"
# renovate: datasource=custom.terragrunt-linux-arm64 depName=gruntwork-io/terragrunt version=1.1.6 versioning=semver
ENV TERRAGRUNT_SHA256_ARM64="44b43df99bae7a309fdb831180bd9efb84fb145cf38a80c139e490395581649d"
# renovate: datasource=custom.tflint-linux-amd64 depName=terraform-linters/tflint versioning=semver
ENV TFLINT_VERSION="0.66.0"
ENV TFLINT_SHA256_AMD64="22be11cadc25cd02401e94c0ccc91aa63467debb8485c2a755d98f4c0a9d1e2e"
# renovate: datasource=custom.tflint-linux-arm64 depName=terraform-linters/tflint version=0.66.0 versioning=semver
ENV TFLINT_SHA256_ARM64="1105a0a5ddee7cdac7957a3475571a946b839192ea1bc0c722c6c4686001067e"
# renovate: datasource=custom.actionlint-linux-amd64 depName=rhysd/actionlint versioning=semver
ENV ACTIONLINT_VERSION="1.7.12"
ENV ACTIONLINT_SHA256_AMD64="8aca8db96f1b94770f1b0d72b6dddcb1ebb8123cb3712530b08cc387b349a3d8"
# renovate: datasource=custom.actionlint-linux-arm64 depName=rhysd/actionlint version=1.7.12 versioning=semver
ENV ACTIONLINT_SHA256_ARM64="325e971b6ba9bfa504672e29be93c24981eeb1c07576d730e9f7c8805afff0c6"

# renovate: datasource=github-releases depName=hashicorp/terraform versioning=hashicorp
ENV TERRAFORM_VERSION="1.17.3"
# renovate: datasource=custom.trivy-linux-amd64 depName=aquasecurity/trivy versioning=semver
ENV TRIVY_VERSION="0.76.2"
ENV TRIVY_SHA256_AMD64="bc0fc726e017b8927a62b2d3531d7a84ee01769daf5c99ed866dced54089fdbf"
# renovate: datasource=custom.trivy-linux-arm64 depName=aquasecurity/trivy version=0.76.2 versioning=semver
ENV TRIVY_SHA256_ARM64="ab9d51f86e6a5fb936f605faff6b593ac51bc378fff4d3e8b9d58358b9c367c3"
# renovate: datasource=custom.gh-linux-amd64 depName=cli/cli versioning=semver
ENV GH_VERSION="2.103.3"
ENV GH_SHA256_AMD64="4c806978ffce1cec70853302a56d70ac6da4f19bae7adca4e1a8ab00633dd91d"
# renovate: datasource=custom.gh-linux-arm64 depName=cli/cli version=2.103.3 versioning=semver
ENV GH_SHA256_ARM64="ee32df2323c8847f5fac6cb6b4b69ca75828e9329a8f22f677021f7b3306ce63"

RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        ansible \
        apt-transport-https \
        ca-certificates \
        curl \
        gpg \
        python3 \
        python3-pip \
        python3-venv \
        ruby-full \
        shellcheck \
        unzip \
        xz-utils \
        yq \
    && rm -rf /var/lib/apt/lists/*

RUN . /etc/os-release \
    && case "${ID}:${VERSION_CODENAME}" in \
        debian:trixie) azure_cli_suite="bookworm" ;; \
        *) azure_cli_suite="${VERSION_CODENAME}" ;; \
    esac \
    && mkdir -p /etc/apt/keyrings \
    && curl -sLS https://packages.microsoft.com/keys/microsoft.asc | \
        gpg --dearmor --yes -o /etc/apt/keyrings/microsoft.gpg \
    && chmod go+r /etc/apt/keyrings/microsoft.gpg \
    && printf 'Types: deb\nURIs: https://packages.microsoft.com/repos/azure-cli/\nSuites: %s\nComponents: main\nArchitectures: %s\nSigned-by: /etc/apt/keyrings/microsoft.gpg\n' \
        "${azure_cli_suite}" "$(dpkg --print-architecture)" \
        > /etc/apt/sources.list.d/azure-cli.sources \
    && apt-get update \
    && apt-get install -y --no-install-recommends azure-cli \
    && rm -rf /var/lib/apt/lists/* \
    && az version

RUN arch="$(dpkg --print-architecture)" \
    && case "${arch}" in \
        amd64) powershell_arch="x64"; powershell_sha256="${POWERSHELL_SHA256_X64}" ;; \
        arm64) powershell_arch="arm64"; powershell_sha256="${POWERSHELL_SHA256_ARM64}" ;; \
        *) echo "Unsupported PowerShell architecture: ${arch}" >&2; exit 1 ;; \
    esac \
    && mkdir -p /opt/microsoft/powershell/7 \
    && curl -fsSL "https://github.com/PowerShell/PowerShell/releases/download/v${POWERSHELL_VERSION}/powershell-${POWERSHELL_VERSION}-linux-${powershell_arch}.tar.gz" -o /tmp/powershell.tar.gz \
    && printf '%s  %s\n' "${powershell_sha256}" /tmp/powershell.tar.gz | sha256sum -c - \
    && tar -xzf /tmp/powershell.tar.gz -C /opt/microsoft/powershell/7 \
    && chmod +x /opt/microsoft/powershell/7/pwsh \
    && ln -sf /opt/microsoft/powershell/7/pwsh /usr/local/bin/pwsh \
    && rm -f /tmp/powershell.tar.gz \
    && pwsh --version

RUN arch="$(dpkg --print-architecture)" \
    && case "${arch}" in \
        amd64) node_arch="x64" ;; \
        arm64) node_arch="arm64" ;; \
        *) echo "Unsupported Node.js architecture: ${arch}" >&2; exit 1 ;; \
    esac \
    && curl -fsSL "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-${node_arch}.tar.xz" -o /tmp/node.tar.xz \
    && rm -rf /usr/local/lib/node_modules /usr/local/include/node /usr/local/bin/node /usr/local/bin/npm /usr/local/bin/npx \
    && tar -xJf /tmp/node.tar.xz -C /usr/local --strip-components=1 \
    && rm -f /tmp/node.tar.xz \
    && node --version \
    && npm --version \
    && npx --version

RUN npm install --global "renovate@${RENOVATE_VERSION}" \
    && renovate-config-validator --version \
    && npm cache clean --force

RUN npm install --global "@openai/codex@${CODEX_VERSION}" \
    && codex --version \
    && npm cache clean --force

# Claude Code CLI. The VS Code extension brings its own copy, but Orca
# workspaces (scripts/orca-vm) have no VS Code server and need this one.
# Pinned here, so the CLI's self-update is off (DISABLE_AUTOUPDATER).
ENV DISABLE_AUTOUPDATER=1
RUN npm install --global "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
    && claude --version \
    && npm cache clean --force

RUN npm install --global "azure-functions-core-tools@${AZURE_FUNCTIONS_CORE_TOOLS_VERSION}" --unsafe-perm true \
    && func --version \
    && npm cache clean --force

RUN arch="$(dpkg --print-architecture)" \
    && case "${arch}" in \
        amd64) terragrunt_arch="amd64"; terragrunt_sha256="${TERRAGRUNT_SHA256_AMD64}" ;; \
        arm64) terragrunt_arch="arm64"; terragrunt_sha256="${TERRAGRUNT_SHA256_ARM64}" ;; \
        *) echo "Unsupported Terragrunt architecture: ${arch}" >&2; exit 1 ;; \
    esac \
    && curl -fsSL "https://github.com/gruntwork-io/terragrunt/releases/download/v${TERRAGRUNT_VERSION}/terragrunt_linux_${terragrunt_arch}" -o /usr/local/bin/terragrunt \
    && printf '%s  %s\n' "${terragrunt_sha256}" /usr/local/bin/terragrunt | sha256sum -c - \
    && chmod +x /usr/local/bin/terragrunt \
    && terragrunt --version

RUN arch="$(dpkg --print-architecture)" \
    && case "${arch}" in \
        amd64) tflint_arch="amd64"; tflint_sha256="${TFLINT_SHA256_AMD64}" ;; \
        arm64) tflint_arch="arm64"; tflint_sha256="${TFLINT_SHA256_ARM64}" ;; \
        *) echo "Unsupported TFLint architecture: ${arch}" >&2; exit 1 ;; \
    esac \
    && curl -fsSL "https://github.com/terraform-linters/tflint/releases/download/v${TFLINT_VERSION}/tflint_linux_${tflint_arch}.zip" -o /tmp/tflint.zip \
    && printf '%s  %s\n' "${tflint_sha256}" /tmp/tflint.zip | sha256sum -c - \
    && unzip -o /tmp/tflint.zip -d /usr/local/bin \
    && rm -f /tmp/tflint.zip \
    && chmod +x /usr/local/bin/tflint \
    && tflint --version

RUN arch="$(dpkg --print-architecture)" \
    && case "${arch}" in \
        amd64) actionlint_sha256="${ACTIONLINT_SHA256_AMD64}" ;; \
        arm64) actionlint_sha256="${ACTIONLINT_SHA256_ARM64}" ;; \
        *) echo "Unsupported actionlint architecture: ${arch}" >&2; exit 1 ;; \
    esac \
    && curl -fsSL "https://github.com/rhysd/actionlint/releases/download/v${ACTIONLINT_VERSION}/actionlint_${ACTIONLINT_VERSION}_linux_${arch}.tar.gz" -o /tmp/actionlint.tar.gz \
    && printf '%s  %s\n' "${actionlint_sha256}" /tmp/actionlint.tar.gz | sha256sum -c - \
    && tar -xzf /tmp/actionlint.tar.gz -C /usr/local/bin actionlint \
    && rm -f /tmp/actionlint.tar.gz \
    && chmod +x /usr/local/bin/actionlint \
    && actionlint -version

RUN . /etc/os-release \
    && curl -fsSL https://apt.releases.hashicorp.com/gpg | \
        gpg --dearmor --yes -o /usr/share/keyrings/hashicorp-archive-keyring.gpg \
    && echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/hashicorp-archive-keyring.gpg] https://apt.releases.hashicorp.com ${VERSION_CODENAME} main" \
        > /etc/apt/sources.list.d/hashicorp.list \
    && apt-get update \
    && apt-get install -y --no-install-recommends \
        packer \
        "terraform=${TERRAFORM_VERSION}-1" \
    && rm -rf /var/lib/apt/lists/*

RUN arch="$(dpkg --print-architecture)" \
    && case "${arch}" in \
        amd64) trivy_arch="64bit"; trivy_sha256="${TRIVY_SHA256_AMD64}" ;; \
        arm64) trivy_arch="ARM64"; trivy_sha256="${TRIVY_SHA256_ARM64}" ;; \
        *) echo "Unsupported Trivy architecture: ${arch}" >&2; exit 1 ;; \
    esac \
    && curl -fsSL "https://github.com/aquasecurity/trivy/releases/download/v${TRIVY_VERSION}/trivy_${TRIVY_VERSION}_Linux-${trivy_arch}.tar.gz" -o /tmp/trivy.tar.gz \
    && printf '%s  %s\n' "${trivy_sha256}" /tmp/trivy.tar.gz | sha256sum -c - \
    && tar -xzf /tmp/trivy.tar.gz -C /usr/local/bin trivy \
    && rm -f /tmp/trivy.tar.gz \
    && trivy --version

# GitHub CLI; .devcontainer/github-auth.sh logs it in with the token
# shared by initialize-host.sh, if any.
RUN arch="$(dpkg --print-architecture)" \
    && case "${arch}" in \
        amd64) gh_sha256="${GH_SHA256_AMD64}" ;; \
        arm64) gh_sha256="${GH_SHA256_ARM64}" ;; \
        *) echo "Unsupported GitHub CLI architecture: ${arch}" >&2; exit 1 ;; \
    esac \
    && curl -fsSL "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_${arch}.tar.gz" -o /tmp/gh.tar.gz \
    && printf '%s  %s\n' "${gh_sha256}" /tmp/gh.tar.gz | sha256sum -c - \
    && tar -xzf /tmp/gh.tar.gz -C /usr/local --strip-components=1 "gh_${GH_VERSION}_linux_${arch}/bin/gh" \
    && rm -f /tmp/gh.tar.gz \
    && gh --version

ENV DEV_ALCHEMY_LIBVIRT_URI="qemu:///session"

# Local VM tooling for KVM-accelerated Linux and Windows self-tests
# (Packer QEMU builds, libvirt user-session domains, and Ansible provisioning).
# Both QEMU system emulators and their UEFI firmware are installed on every
# host architecture: the native one runs guests with KVM, the other one runs
# cross-architecture guests (arm64 on amd64 and vice versa) under TCG, which
# build benchmarks measure as well. This matches the Linux host packages in
# scripts/linux/sailwright-install-dependencies.sh. Desktop GUI viewers
# (qemu-system-gui, virt-manager, virt-viewer) remain omitted, while headless
# SPICE modules required by Sailwright's libvirt domain XML and
# build/provision runtime helpers (ipxe-qemu, libarchive-tools, sshpass,
# python3-winrm) are included.
# apt-cacher-ng is a local apt caching proxy for comparing guest package
# downloads with a cold and a warm cache; the package does not start it.
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        ovmf \
        qemu-efi-aarch64 \
        qemu-system-arm \
        qemu-system-x86 \
        apt-cacher-ng \
        ipxe-qemu \
        libarchive-tools \
        libvirt-clients \
        libvirt-daemon \
        libvirt-daemon-driver-qemu \
        libvirt-daemon-driver-storage \
        passt \
        python3-winrm \
        qemu-system-modules-spice \
        qemu-utils \
        sshpass \
        swtpm \
        swtpm-tools \
        virtinst \
        xorriso \
    && rm -rf /var/lib/apt/lists/*

RUN go install github.com/securego/gosec/v2/cmd/gosec@v2.30.0

# postCreateCommand installs the binary for the configured root user.
RUN ln -s /root/.opencode/bin/opencode /usr/local/bin/opencode

# Fail closed: no OpenCode provider is usable until .devcontainer/opencode-policy.sh
# allows the ones in OPENCODE_ALLOWED_PROVIDERS (postCreate and postStart).
RUN mkdir -p /root/.config/opencode \
    && printf '%s\n' '{"$schema":"https://opencode.ai/config.json","policies":[{"action":"provider.use","resource":"*","effect":"deny"}]}' \
        >/root/.config/opencode/opencode.json \
    && chmod 600 /root/.config/opencode/opencode.json
