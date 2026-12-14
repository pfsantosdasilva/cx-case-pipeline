VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
FUNCS := api worker events sweeper
VERSION_PKG := github.com/PaulinhoEletron/cx-case-pipeline/internal/version.Version

GOBIN := $(shell go env GOPATH)/bin
export PATH := $(PATH):$(GOBIN)

# Optional local settings (ALERT_EMAIL, AWS_REGION, ...).
-include .env
# Laptop default; CI (GitHub sets CI=true) uses the OIDC credentials instead.
ifeq ($(CI),)
AWS_PROFILE ?= paulo
export AWS_PROFILE
endif
AWS_REGION ?= us-east-1
export AWS_REGION
TF := terraform -chdir=infra
TFB := terraform -chdir=infra/bootstrap
WEBHOOK_SECRET_PARAM := /cx-case-pipeline/webhook-secret
ORIGIN_SECRET_PARAM := /cx-case-pipeline/origin-auth
AGENT_HASH_PARAM := /cx-case-pipeline/agent-password-hash
SESSION_KEY_PARAM := /cx-case-pipeline/session-key
API_FN := cx-case-pipeline-api
WORKER_FN := cx-case-pipeline-worker
EVENTS_FN := cx-case-pipeline-events
SWEEPER_FN := cx-case-pipeline-sweeper

.PHONY: e2e-aws sweep bus-peek events emit-incident emit-handoff help fmt fmt-fix lint test test-integration build vuln dev down clean webhook-sample worker tf-init tf-fmt tf-validate plan cost-check webhook-secret origin-secret origin-secret-rotate agent-password session-key-rotate outputs bootstrap-init bootstrap-plan bootstrap-apply kill revive kill-status cost-report

help: ## Show targets
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "%-16s %s\n", $$1, $$2}'

fmt: ## Fail if any file is not gofmt-formatted
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "not formatted:"; echo "$$out"; exit 1; fi

fmt-fix: ## Format files in place
	gofmt -w .

lint: ## go vet + golangci-lint
	go vet ./...
	golangci-lint run ./...

test: ## Tests with race detector and coverage
	go test -race -count=1 -coverprofile=coverage.out ./...

test-integration: ## Integration tests against the compose stack
	docker compose up -d --wait
	AWS_ACCESS_KEY_ID=local AWS_SECRET_ACCESS_KEY=local go test -race -count=1 -tags=integration ./...

e2e: ## Local end-to-end gate: stack, api, worker, signed webhook, classification, idempotency
	@bash scripts/e2e.sh

e2e-aws: ## Production end-to-end check through Cloudflare (creates one test case)
	@bash scripts/e2e-aws.sh

dev: ## Start the compose stack and run the API locally
	docker compose up -d --wait
	@envfile=.env; [ -f $$envfile ] || envfile=.env.example; \
	set -a; . ./$$envfile; set +a; go run ./cmd/localsetup && go run ./cmd/api

down: ## Stop the compose stack and remove volumes
	docker compose down -v

worker: ## Run the local queue worker against the compose stack (after `make dev` or `docker compose up`)
	@envfile=.env; [ -f $$envfile ] || envfile=.env.example; \
	set -a; . ./$$envfile; set +a; go run ./cmd/localsetup && go run ./cmd/worker

sweep: ## Run one outbox sweep against the compose stack (re-publishes stuck case events)
	@envfile=.env; [ -f $$envfile ] || envfile=.env.example; \
	set -a; . ./$$envfile; set +a; go run ./cmd/localsetup && go run ./cmd/sweeper

events: ## Run the local events consumer (cx-bus events from the local events queue)
	@envfile=.env; [ -f $$envfile ] || envfile=.env.example; \
	set -a; . ./$$envfile; set +a; go run ./cmd/localsetup && go run ./cmd/events

emit-incident: ## Send a sample incident.detected to the local events queue (ID=<event id> to repeat one)
	@envfile=.env; [ -f $$envfile ] || envfile=.env.example; \
	set -a; . ./$$envfile; set +a; go run ./cmd/emitevent incident.detected $(ID)

emit-handoff: ## Send a sample handoff.requested to the local events queue (ID=<event id> to repeat one)
	@envfile=.env; [ -f $$envfile ] || envfile=.env.example; \
	set -a; . ./$$envfile; set +a; go run ./cmd/emitevent handoff.requested $(ID)

bus-peek: ## Print the events published to the local bus-out queue (does not remove them)
	@envfile=.env; [ -f $$envfile ] || envfile=.env.example; \
	set -a; . ./$$envfile; set +a; go run ./cmd/buspeek

webhook-sample: ## Send a signed sample webhook to the local API (needs `make dev` running)
	@envfile=.env; [ -f $$envfile ] || envfile=.env.example; \
	set -a; . ./$$envfile; set +a; go run ./cmd/webhooksign $(REF)

build: ## Build all packages and the Lambda zips (linux/arm64, provided.al2023)
	go build ./...
	@for fn in $(FUNCS); do \
		echo "building $$fn"; \
		CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w -X $(VERSION_PKG)=$(VERSION)" \
			-tags lambda.norpc -o dist/$$fn/bootstrap ./cmd/$$fn || exit 1; \
		rm -f dist/$$fn.zip; \
		(cd dist/$$fn && zip -q -X ../$$fn.zip bootstrap) || exit 1; \
	done

clean: ## Remove build output
	rm -rf dist coverage.out

vuln: ## Scan dependencies and stdlib for known vulnerabilities
	govulncheck ./...

tf-fmt: ## terraform fmt -check on infra/
	$(TF) fmt -check -recursive

tf-validate: ## terraform init -backend=false + validate (no AWS needed)
	$(TF) init -backend=false -input=false
	$(TF) validate

tf-init: ## terraform init with the state bucket for this AWS account
	@account="$$(aws sts get-caller-identity --query Account --output text)" || exit 1; \
	bucket="paulofsantos-tfstate-$$account"; \
	if ! aws s3api head-bucket --bucket "$$bucket" 2>/dev/null; then \
		echo "State bucket $$bucket does not exist. Create it once with:"; \
		echo "  aws s3api create-bucket --bucket $$bucket --region $(AWS_REGION)"; \
		echo "  aws s3api put-bucket-versioning --bucket $$bucket --versioning-configuration Status=Enabled"; \
		echo "  aws s3api put-bucket-encryption --bucket $$bucket --server-side-encryption-configuration '{\"Rules\":[{\"ApplyServerSideEncryptionByDefault\":{\"SSEAlgorithm\":\"AES256\"}}]}'"; \
		echo "  aws s3api put-public-access-block --bucket $$bucket --public-access-block-configuration BlockPublicAcls=true,IgnorePublicAcls=true,BlockPublicPolicy=true,RestrictPublicBuckets=true"; \
		echo "(outside us-east-1 add --create-bucket-configuration LocationConstraint=<region>)"; \
		exit 1; \
	fi; \
	$(TF) init -input=false -backend-config=bucket=$$bucket -backend-config=region=$(AWS_REGION)

bootstrap-init: ## terraform init for infra/bootstrap (OIDC roles, owner only)
	$(MAKE) tf-init TF="$(TFB)"

bootstrap-plan: bootstrap-init ## Plan the OIDC roles (read-only) and cost-check the plan
	@mkdir -p dist
	@# Keep managing the provider if this state owns it; otherwise create it only if absent.
	@if $(TFB) state list 2>/dev/null | grep -q '^aws_iam_openid_connect_provider.github'; then create=true; \
	elif aws iam list-open-id-connect-providers --query 'OpenIDConnectProviderList[].Arn' --output text | grep -q 'oidc-provider/token.actions.githubusercontent.com'; \
		then create=false; else create=true; fi; \
		echo "create_oidc_provider=$$create"; \
		$(TFB) plan -input=false -out=../../dist/bootstrap.plan -var create_oidc_provider=$$create
	$(TFB) show -json ../../dist/bootstrap.plan > dist/bootstrap.plan.json
	$(MAKE) cost-check PLAN_JSON=dist/bootstrap.plan.json

bootstrap-apply: ## Apply the saved bootstrap plan (interactive, owner only, never in CI)
	@test -f dist/bootstrap.plan || { echo "run make bootstrap-plan first"; exit 1; }
	@read -p "Apply dist/bootstrap.plan to the AWS account? [y/N] " a; [ "$$a" = y ] || { echo aborted; exit 1; }
	$(TFB) apply -input=false ../../dist/bootstrap.plan

plan: build ## Build, terraform plan (read-only), then cost-check the plan
	@test -n "$(ALERT_EMAIL)" || { echo "ALERT_EMAIL is not set (see .env.example)"; exit 1; }
	$(TF) plan -input=false -out=../dist/tf.plan -var alert_email=$(ALERT_EMAIL)
	$(TF) show -json ../dist/tf.plan > dist/tf.plan.json
	$(MAKE) cost-check

cost-check: ## Fail if the plan JSON has forbidden resources (default dist/tf.plan.json)
	go run ./cmd/costcheck $(PLAN_JSON)

webhook-secret: ## Create the SSM webhook secret if missing (value is never printed)
	@if aws ssm get-parameter --name $(WEBHOOK_SECRET_PARAM) --query Parameter.Version --output text >/dev/null 2>&1; then \
		echo "$(WEBHOOK_SECRET_PARAM) already exists"; \
	else \
		aws ssm put-parameter --name $(WEBHOOK_SECRET_PARAM) --type SecureString \
			--value "$$(openssl rand -base64 48)" --no-overwrite --tags Key=project,Value=cx-case-pipeline >/dev/null \
		&& echo "created $(WEBHOOK_SECRET_PARAM)"; \
	fi

origin-secret: ## Create the SSM origin-auth secret if missing (value is never printed)
	@if aws ssm get-parameter --name $(ORIGIN_SECRET_PARAM) --query Parameter.Version --output text >/dev/null 2>&1; then \
		echo "$(ORIGIN_SECRET_PARAM) exists"; \
	else \
		aws ssm put-parameter --name $(ORIGIN_SECRET_PARAM) --type SecureString \
			--value "$$(openssl rand -hex 32)" --no-overwrite --tags Key=project,Value=cx-case-pipeline >/dev/null \
		&& echo "created $(ORIGIN_SECRET_PARAM)"; \
	fi
	@echo "Copy it from the AWS console: Systems Manager > Parameter Store > $(ORIGIN_SECRET_PARAM) > Show decrypted value"

origin-secret-rotate: ## Replace the origin-auth secret with a new random value (never printed); then update Cloudflare and restart the API
	@aws ssm put-parameter --name $(ORIGIN_SECRET_PARAM) --type SecureString \
		--value "$$(openssl rand -hex 32)" --overwrite --query Version --output text \
		| sed 's|^|$(ORIGIN_SECRET_PARAM) is now version |'
	@echo "1. Cloudflare: Rules > Request Header Transform rule > X-Origin-Auth = new value (AWS console > Parameter Store > Show decrypted value)"
	@echo "2. make kill && make revive  (forces a cold start so the API reads the new value)"

agent-password: ## Set the support-agent password (hidden prompt; only a PBKDF2 hash goes to SSM); creates the session key if missing
	@bash -c 'set -eu; \
		read -rsp "Agent password: " p1 </dev/tty; echo >&2; read -rsp "Repeat password: " p2 </dev/tty; echo >&2; \
		[ -n "$$p1" ] && [ "$$p1" = "$$p2" ] || { echo "empty or different passwords" >&2; exit 1; }; \
		hash="$$(printf "%s\n" "$$p1" | go run ./cmd/agentpass)"; unset p1 p2; \
		aws ssm put-parameter --name $(AGENT_HASH_PARAM) --type SecureString --value "$$hash" --no-overwrite \
			--tags Key=project,Value=cx-case-pipeline >/dev/null 2>&1 \
		|| aws ssm put-parameter --name $(AGENT_HASH_PARAM) --type SecureString --value "$$hash" --overwrite >/dev/null; \
		echo "$(AGENT_HASH_PARAM) saved"'
	@if aws ssm get-parameter --name $(SESSION_KEY_PARAM) --query Parameter.Version --output text >/dev/null 2>&1; then \
		echo "$(SESSION_KEY_PARAM) exists"; \
	else \
		aws ssm put-parameter --name $(SESSION_KEY_PARAM) --type SecureString \
			--value "$$(openssl rand -hex 32)" --no-overwrite --tags Key=project,Value=cx-case-pipeline >/dev/null \
		&& echo "created $(SESSION_KEY_PARAM)"; \
	fi
	@echo "The API reads both at cold start: make kill && make revive to apply a changed password now."

session-key-rotate: ## Replace the session key (logs every agent out; value never printed)
	@aws ssm put-parameter --name $(SESSION_KEY_PARAM) --type SecureString \
		--value "$$(openssl rand -hex 32)" --overwrite --query Version --output text \
		| sed 's|^|$(SESSION_KEY_PARAM) is now version |'
	@echo "make kill && make revive  (cold start) so the API uses the new key"

outputs: ## Show the Terraform outputs (none are sensitive)
	$(TF) output

kill: ## EMERGENCY: reserved concurrency 0 on all Lambdas and disable the queue mappings
	API_FN=$(API_FN) WORKER_FN=$(WORKER_FN) EVENTS_FN=$(EVENTS_FN) SWEEPER_FN=$(SWEEPER_FN) scripts/killswitch.sh kill

revive: ## Undo `make kill`: remove the concurrency cap and re-enable the queue mappings
	API_FN=$(API_FN) WORKER_FN=$(WORKER_FN) EVENTS_FN=$(EVENTS_FN) SWEEPER_FN=$(SWEEPER_FN) scripts/killswitch.sh revive

kill-status: ## Show reserved concurrency of all Lambdas and the mapping states (read-only)
	API_FN=$(API_FN) WORKER_FN=$(WORKER_FN) EVENTS_FN=$(EVENTS_FN) SWEEPER_FN=$(SWEEPER_FN) scripts/killswitch.sh status

cost-report: ## Month-to-date cost: this project (tag) and the account total (read-only)
	scripts/cost-report.sh
