# Syncing with upstream MediaMTX

Rebuild MediaMTX Fusion after syncing with upstream. The built-in `--upgrade` command targets official upstream binaries, which do not include MediaMTX Fusion extensions.

## Prepare a merge

Start on a clean fork branch with your local changes committed. The [sync script](../../scripts/sync-upstream.sh) adds the official `bluenviron/mediamtx` remote as `upstream` if missing, fetches its `main` branch without tags, and prepares a local merge for review. It leaves `origin` and the fork's commit history intact and never pushes.

```sh
git switch main
git pull --ff-only origin main
sh scripts/sync-upstream.sh
```

## Review, verify and commit

If already up to date, there is nothing to commit. Otherwise, resolve any conflicts and stage the resolved files with `git add`. Review the staged changes, regenerate assets and run the checks before committing. Use `git merge --abort` to cancel a pending merge.

```sh
git diff --cached --stat
go generate ./...
go test ./internal/servers/httpflv ./internal/servers/httpfmp4 ./internal/conf ./internal/auth
go test ./internal/dashboard ./internal/protocols/rtmp ./internal/servers/rtmp ./internal/forward/rtmp
go test ./internal/core -run '^Test(HTTPFLV|HTTPFMP4|HEVCLegacy|Dashboard|DashboardConfig|DashboardGB28181)$'
go run ./internal/apidocsgen --check
git commit --no-edit
git push origin main
```

When syncing media paths, review the [native changes and ownership rules](7-fusion-media-performance.md) and [pinned library patches](8-fusion-media-libraries.md). Use the [Fusion and upstream benchmark](9-fusion-rtsp-performance.md) to repeat the comparison after the merge.
