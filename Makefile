WORKDIR      ?= /ws

# Docker commands
DOCKER ?= docker
DOCKER_BUILD = $(DOCKER) build
DOCKER_RUN = $(DOCKER) run
DOCKER_RUN_MODE = $(shell if [ -t 0 ]; then echo -it; else echo -t; fi)
DOCKER_RM = $(DOCKER) rmi

DOCKER_RUN_ARGS = $(DOCKER_RUN_MODE) --rm -v $(PWD):$(WORKDIR) -w $(WORKDIR)
DOCKER_FILE = .docker/Dev.dockerfile
DOCKER_IMAGE = local/golang-mcp-servers-builder:dev

TESTS := ./cmd/... ./core/... ./examples/...
 
clear:
	@($(DOCKER_RM) $(DOCKER_IMAGE) &>/dev/null || true); echo "Done."

dev-image:
	@$(DOCKER_BUILD) -f $(DOCKER_FILE) -t $(DOCKER_IMAGE) .

dev-shell:
	$(DOCKER_RUN) $(DOCKER_RUN_ARGS) $(DOCKER_IMAGE)

unit-tests:
	$(DOCKER_RUN) $(DOCKER_RUN_ARGS) $(DOCKER_IMAGE) go-tests -v -no-cache -p=1 $(TESTS)

build-in-directory:
	@if [ -z "$(DIRECTORY)" ]; then \
		echo "Error: DIRECTORY variable is not set"; \
		exit 1; \
	fi
	@echo "Building in directory: $(DIRECTORY)"
	@for dir in $(shell ls -d $(DIRECTORY)/*); do \
		[ -d "$${dir}" ] || continue; \
		printf "%-50s" "$${dir}:"; \
		($(DOCKER_RUN) $(DOCKER_RUN_ARGS) $(DOCKER_IMAGE) go build -o /dev/null -buildvcs=false ./$${dir}/... && echo "OK") || echo "FAIL"; \
	done

build-servers: DIRECTORY ?= cmd
build-servers: build-in-directory

build-examples: DIRECTORY ?= examples
build-examples: build-in-directory

# ---------------------------------------------------------------------------
# Local build / install / uninstall (host toolchain, no Docker)
#
#   make list
#   make install                                  # all servers -> $$HOME/.local/bin
#   make install SERVERS="git-mcp time-mcp"       # selected servers only
#   make install BINDIR=/usr/local/bin SUDO=sudo  # custom location (may need sudo)
#   make uninstall                                # all installed servers
#   make uninstall SERVERS=fetch-mcp              # selected servers only
#
# Binary names are the subdirectory names under cmd/. Binaries are built in a
# temporary directory (never inside the repo) and then copied to BINDIR.
# ---------------------------------------------------------------------------
SERVERS ?= all
BINDIR  ?= $(HOME)/.local/bin
SUDO    ?=
GO      ?= go

ALL_SERVERS := $(sort $(patsubst cmd/%/,%,$(dir $(wildcard cmd/*/main.go))))
SELECTED    := $(if $(filter all,$(SERVERS)),$(ALL_SERVERS),$(SERVERS))

.PHONY: list check-servers install uninstall

list:
	@echo "Available servers:"; for s in $(ALL_SERVERS); do echo "  $$s"; done
	@echo "Install dir (BINDIR): $(BINDIR)"

check-servers:
	@if [ -z "$(strip $(SERVERS))" ]; then \
		echo "Error: SERVERS is empty; use 'all' or at least one of: $(ALL_SERVERS)"; exit 1; \
	fi
	@for s in $(SELECTED); do \
		case " $(ALL_SERVERS) " in *" $$s "*) ;; \
		*) echo "Error: unknown server '$$s'. Available: $(ALL_SERVERS)"; exit 1;; esac; \
	done

install: check-servers
	@if [ -z "$(strip $(BINDIR))" ]; then echo "Error: BINDIR is empty"; exit 1; fi
	@if [ ! -d "$(BINDIR)" ]; then \
		$(SUDO) mkdir -p "$(BINDIR)" || { echo "Error: cannot create $(BINDIR) (try SUDO=sudo or another BINDIR)"; exit 1; }; \
		echo "Created $(BINDIR)"; \
	fi
	@tmp=$$(mktemp -d "$${TMPDIR:-/tmp}/mcp-install.XXXXXX") || exit 1; trap 'rm -rf "$$tmp"' EXIT; \
	for s in $(SELECTED); do \
		printf "%-30s" "$$s:"; \
		$(GO) build -trimpath -buildvcs=false -o "$$tmp/$$s" ./cmd/$$s || { echo "BUILD FAILED"; exit 1; }; \
		$(SUDO) install -m 0755 "$$tmp/$$s" "$(BINDIR)/$$s" \
			|| { echo "INSTALL FAILED (try SUDO=sudo or another BINDIR)"; exit 1; }; \
		echo "installed -> $(BINDIR)/$$s"; \
	done
	@case ":$$PATH:" in \
		*":$(BINDIR):"*) ;; \
		*) echo; \
		   echo "NOTE: $(BINDIR) is not in your PATH. Add it, e.g.:"; \
		   echo "  echo 'export PATH=\"$(BINDIR):\$$PATH\"' >> ~/.zshrc   # zsh (macOS default)"; \
		   echo "  echo 'export PATH=\"$(BINDIR):\$$PATH\"' >> ~/.bashrc  # bash"; \
		   echo "then restart your shell (or run: source ~/.zshrc)";; \
	esac

uninstall: check-servers
	@for s in $(SELECTED); do \
		printf "%-30s" "$$s:"; \
		if [ -f "$(BINDIR)/$$s" ] || [ -L "$(BINDIR)/$$s" ]; then \
			$(SUDO) rm -f "$(BINDIR)/$$s" && echo "removed" || { echo "REMOVE FAILED"; exit 1; }; \
		else echo "not installed"; fi; \
	done
