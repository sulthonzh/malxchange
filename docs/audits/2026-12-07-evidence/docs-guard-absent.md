# Red proof: the #88 docs-path lint guard never landed (completion)

Finding: issue #88's acceptance - "`make lint` gains (or a docs test asserts)
that every path referenced in README/DEPLOYMENT_OPTIONS exists in the tree" -
is unmet. The file references were fixed by hand (PR #130); the guard was
never added.

```bash
# repo root, main @ a03a343
sed -n '144,167p' Makefile
grep -rn 'README\|DEPLOYMENT_OPTIONS' --include='*_test.go' internal/ cmd/ | head -3
```

Verbatim output (the full lint target - no step reads README.md or
DEPLOYMENT_OPTIONS.md):

```
lint:
	go vet ./...
	@out=$$(gofmt -l cmd internal); if [ -n "$$out" ]; then echo "gofmt needed: $$out"; exit 1; fi
	@hits=$$(grep -rnF 'Status()[' --include='*.go' cmd internal); if [ -n "$$hits" ]; then \
		echo "positional Status() index — map order is random; select by market (docs/agents/review-checklist.md):"; echo "$$hits"; exit 1; fi
	@hits=$$( { grep -rnE '(DROP|CREATE) DATABASE (IF EXISTS )?malxchange_[a-z0-9]+' --include='*_test.go' internal; \
	           grep -rnE '"malxchange_it[a-z0-9_]*"' --include='*_test.go' internal | grep -vE 'malxchange_it[a-z]*(_" \+ hex|" \+ variant)'; } ); if [ -n "$$hits" ]; then \
		echo "fixed IT database name — mint a per-binary throwaway (docs/agents/review-checklist.md):"; echo "$$hits"; exit 1; fi
	@hits=$$(grep -rnE 'anvilSend\(t, [A-Za-z0-9_.]+, [A-Za-z0-9_.]+, nil, big\.' --include='*.go' internal); if [ -n "$$hits" ]; then \
		echo "nil-To value send — shapes a contract-creation tx anvil accepts but never mines; pass an explicit recipient (docs/agents/review-checklist.md):"; echo "$$hits"; exit 1; fi
	@{ grep -rhoE '\$$\{MAL_[A-Z0-9_]+' deploy/*.yaml 2>/dev/null | sed 's/\$${//'; \
	   grep -rhoE '(os\.Getenv|EnvDefault)\("MAL_[A-Z0-9_]+' --include='*.go' cmd internal | grep -oE 'MAL_[A-Z0-9_]+'; } \
	  | grep -vE 'MAL_(TEST_|PG_|KAFKA_|HTTP_|UNSET_)' | sort -u > /tmp/mal_wanted.$$$$; \
	 grep -hoE '^MAL_[A-Z0-9_]+' deploy/env.example | sort -u > /tmp/mal_have.$$$$; \
	 missing=$$(comm -23 /tmp/mal_wanted.$$$$ /tmp/mal_have.$$$$); rm -f /tmp/mal_wanted.$$$$ /tmp/mal_have.$$$$; \
	 if [ -n "$$missing" ]; then echo "operator-tunable MAL_* vars absent from deploy/env.example:"; echo "$$missing"; exit 1; fi
	@hits=$$(grep -rnE "['\`]/api/" apps/web/src --include='*.ts' --include='*.vue' 2>/dev/null); if [ -n "$$hits" ]; then \
		echo "apps/web hardcodes the /api prefix — useApi's base URL already carries it, so the fetch 404s on /api/api (docs/agents/review-checklist.md):"; echo "$$hits"; exit 1; fi
	@hits=$$(grep -rn "memberCall(" apps/admin/e2e 2>/dev/null | grep "'/api/"); if [ -n "$$hits" ]; then \
		echo "admin e2e memberCall paths carry /api — MEMBER_API already ends in it, so the request hits /api/api (docs/agents/review-checklist.md):"; echo "$$hits"; exit 1; fi
	@hits=$$(grep -n "healthz" deploy/docker-compose.yaml deploy/compose.test.yaml 2>/dev/null | grep -v readyz); if [ -n "$$hits" ]; then \
		echo "compose healthchecks must probe /readyz, never /healthz — liveness answers OK unconditionally (docs/agents/review-checklist.md):"; echo "$$hits"; exit 1; fi
	@if ! out=$$(cd deploy && docker compose -f docker-compose.yaml config -q 2>&1 && docker compose -f docker-compose.yaml -f compose.test.yaml config -q 2>&1); then \
		echo "compose overlay invalid — a broken compose file blocks every make target that boots the stack:"; echo "$$out"; exit 1; fi
--- README/DEPLOYMENT_OPTIONS referenced by any test? ---
(zero hits above = the docs-path guard does not exist)
```

Verdict: **RED-PROVEN** - the lint target has no docs-path check and no
test references the docs. Completion: a make-lint step (or spec test) that
extracts repo-relative paths from README.md and DEPLOYMENT_OPTIONS.md and
asserts each exists in the tree.
