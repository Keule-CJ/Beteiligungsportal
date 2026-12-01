We want to turn the "Welldone LLC — Private Wealth & Beteiligungsportal" Gemini Canvas app into a self-hosted, containerized web application with server-side persistence and real-time synchronization across all open browser windows.

### 1. Extracting & Cleaning the Source
- If you still have the Canvas chat open, export/copy the full HTML directly from Canvas (or if exporting from the shared preview page, switch DevTools Console context from `top` to the `shim.html` / `scf.usercontent.goog` iframe and export `document.documentElement.outerHTML`).
- Strip all `<script data-bard-client-injected="true">` / `ws-interception-config` wrapper scripts injected by Gemini Canvas so only the clean HTML, CSS, and vanilla JS remain.

### 2. Repository, CI/CD & GHCR
- Create a clean Git repository with:
  - A proper `.gitignore` (Go build artifacts, local `.db`/`.db-wal`/`.db-shm`, `.env`, IDE/OS files).
  - A multi-stage `Dockerfile` (producing a small static Go binary + embedded static assets via `go:embed`).
  - A GitHub Actions workflow (`.github/workflows/deploy.yml`) that runs `go test ./...`, builds and pushes the image to **GitHub Container Registry** (`ghcr.io/<owner>/welldone:latest`) on pushes to `main` (using `GITHUB_TOKEN`), and then triggers a rollout webhook:
    ```bash
    curl -fsS -X POST "https://8bj.de/api/server/deploy/welldone" \
      -H "Authorization: Bearer ${DEPLOY_WEBHOOK_SECRET}"
    ```
    (passing `DEPLOY_WEBHOOK_SECRET` from GitHub repository secrets; `X-Hub-Signature-256` is also supported if preferred).

### 3. Tech Stack & Architecture (Go + Vanilla JS + SSE)
- **Backend in Go** serving the embedded frontend and API on a single listener:
  - Support `UNIX` socket listening (`UNIX=/run/app/apiserver.sock` with `os.Chmod(socketPath, 0666)` and graceful unlink on SIGINT/SIGTERM) with a `PORT` fallback (e.g. `:8080`) for local dev.
  - Keep the **vanilla JS** frontend (no heavy framework rewrite or npm build needed).
- **Authentication & Role Separation**:
  - Replace the client-side `state.meta.adminPin` check (`"2026"` stored in `localStorage`) with real server-side authentication endpoints (e.g., `POST /api/auth/login`, `POST /api/auth/logout`, `GET /api/auth/me`, `POST /api/auth/pin` using an `HttpOnly`, `SameSite=Lax`, `Secure` signed cookie or session token).
  - Never send `adminPin` or secrets in the public state JSON.
  - Keep per-window UI preferences (`displayCurrency` USD/EUR, active tab, open modal) in local browser storage so toggling currency in one window doesn't flip other open windows.
- **Persistence & Real-Time Multi-Window Sync (SSE)**:
  - Store shared portfolio data (`meta.companyName`, `meta.isDemo`, `meta.eurUsdRate`, `cash`, `shareholders`, `projects`, `expenses`, `snapshots`, `journal`) in **`/data`** (configurable via `DATA_DIR=/data`), e.g. SQLite (`/data/welldone.db` in WAL mode — preferably pure-Go `modernc.org/sqlite` so `CGO_ENABLED=0` static builds work cleanly).
  - Expose **`GET /api/events` (Server-Sent Events)** to push `{ rev, state }` to all connected browser windows whenever state changes (`EventSource` auto-reconnects if the container restarts during a deploy).
  - For simultaneous editing without silent overwrites, either:
    - (**Recommended**) Move the ~9 mutation formulas (deposit, withdrawal, expense, cancel expense, create project, project action, cancel history, checklist, FX rate) to server-side command endpoints (`POST /api/actions/...`) executed atomically under a mutex against the latest DB state, then broadcast the updated snapshot via SSE; **or**
    - Use `PUT /api/state` with optimistic concurrency (`expectedRev` -> `409 Conflict` on stale writes).

### 4. Configuration & Container Runtime Constraints
- Provide all runtime configuration via environment variables (no secrets baked into the image):
  - `UNIX` (e.g. `/run/app/apiserver.sock`) / `PORT` (fallback `8080`)
  - `DATA_DIR` (default `/data`)
  - `ADMIN_PIN` / `INITIAL_PASSWORD` (used to seed the initial admin credential hash in `/data` if not already set; changing it in the UI persists in `/data`)
  - `SESSION_SECRET` (optional override; if unset, auto-generate and persist in `/data` so sessions survive restarts)
- **Host security constraints** (design the Dockerfile/app to be compatible with all of these):
  - Container runs with `--network=none` (zero outbound internet needed), `--read-only` root filesystem, `--cap-drop=ALL`, `--security-opt=no-new-privileges:true`, and `--user=10001:10001`.
  - Only `/data` (`DATA_DIR`), `/run/app` (for `apiserver.sock`), and `/tmp` (tmpfs) are writable—do not write logs or files anywhere else on the container filesystem.
