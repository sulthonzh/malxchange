# Red proof: gosec and trivy-image jobs absent (completion of #92)

Finding: issue #92's fix text - "govulncheck + gosec + trivy (fs and image)
jobs failing on high" - is partially landed: govulncheck and trivy-fs exist
(ci.yml:148-167); **gosec does not exist anywhere, and no image scan
exists** (build-images builds and discards unscanned).

```bash
# repo root, main @ a03a343
grep -nE 'gosec|trivy' .github/workflows/ci.yml
grep -nE 'trivy.*(image|docker)|docker scan' .github/workflows/ci.yml || echo '(zero: no image scan anywhere)'
sed -n '76,81p' .github/workflows/ci.yml
```

Verbatim output:

```
144:  # vulnerabilities reachable from this module's own call graph; trivy
160:  trivy-fs:
166:          docker run --rm -v "$PWD:/repo" aquasec/trivy:0.76.1 fs \
--- image scanning? ---
(zero: no image scan anywhere)
--- build-images job ---
  build-images:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - name: Build the service images (Go services + the admin app)
        run: cd deploy && docker compose -f docker-compose.yaml build
```

Verdict: **RED-PROVEN** - gosec has zero hits in ci.yml (only a comment at
line 144 and the trivy-fs job); no trivy image/docker scan exists; the
build-images job builds without scanning. Completion: add a gosec job
(golangci-lint with the gosec linter, or securego/gosec) and scan the built
images (trivy image with CRITICAL/HIGH exit-code 1) inside build-images.
