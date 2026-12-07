# Red proof: no LICENSE exists; .gitignore traps the obvious fix (S2, issue #95 false closure)

Finding: issue #95's acceptance - "`LICENSE` exists at the repo root and
`git ls-files LICENSE` prints it" - is not met. PR #130 closed #95 without
adding the file. The remote 404s on main (independently verified: GET
https://api.github.com/repos/syaikhipin/malxchange/contents/LICENSE?ref=main
returns 404; repo metadata carries "license": null).

```bash
# repo root, main @ a03a343
git ls-files LICENSE
git check-ignore -v LICENSE
sed -n '249p' README.md
sed -n '11,13p' .gitignore
```

Verbatim output:

```
git ls-files LICENSE -> [] (empty = untracked)
.gitignore:13:/LICENSE	LICENSE
--- README.md:249 ---
MIT — see [LICENSE](LICENSE) for details.
--- .gitignore:11-13 ---
/README.md
/DEVELOP.md
/LICENSE
```

Verdict: **RED-PROVEN** - no LICENSE file is tracked; `git check-ignore -v`
shows `.gitignore:13` actively ignoring `/LICENSE`, so a plain
`git add LICENSE` silently no-ops (the same vestigial legacy-source-drop
block also ignores `/README.md` at line 11 while README.md is tracked);
README.md:249 dangles an MIT link under the MIT badge. Completion: add the
MIT LICENSE (copyright syaikhipin) and remove the two legacy ignore entries
for tracked paths - a ready fix exists on branch
fix/license-and-ignore-traps (commit 8ce17fc, +21/-2).
