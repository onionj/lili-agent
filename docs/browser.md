# Live browsing with PinchTab

Lili connects to a dedicated [PinchTab server](https://github.com/pinchtab/pinchtab/releases/tag/v0.15.2). The integration was tested with 0.15.2 and Chrome. Browsing is optional. Lili can start and chat without either dependency.

## Local setup

Install Chrome or Chromium and the PinchTab binary for your platform. Verify the release checksum. Run PinchTab as an unprivileged user with a dedicated home directory. Keep its browser sandbox enabled.

Create a private configuration. Replace the sample domains with the actual hosts you want to allow, including required login hosts.

```sh
umask 077
mkdir -p "$HOME/.config/lili-pinchtab"
export PINCHTAB_CONFIG="$HOME/.config/lili-pinchtab/config.json"
export PINCHTAB_TOKEN="$(openssl rand -hex 32)"
```

Save this JSON at the new config path. Keep the token in a secret store for restarts.

```json
{
  "server": {"port": "9867", "bind": "127.0.0.1"},
  "security": {
    "allowedDomains": ["example.org", "www.example.org"],
    "allowScreencast": true
  },
  "instanceDefaults": {"mode": "headless", "maxTabs": 5, "tabEvictionPolicy": "reject"},
  "multiInstance": {"strategy": "explicit"}
}
```

For a persistent developer setup, place the verified executable at `~/.config/lili-pinchtab/pinchtab` or on PATH. With the variables above still set, save the token once. Skip this step if you already have a token.

```sh
(umask 077; set -C; printf '%s\n' "$PINCHTAB_TOKEN" > "$HOME/.config/lili-pinchtab/token")
unset PINCHTAB_CONFIG PINCHTAB_TOKEN
make browser
```

With both variables unset, `make browser` uses that directory's config.json, token and isolated home/. Otherwise supply both variables explicitly and have pinchtab on PATH. Use the actual server.port in the panel. Keep this terminal open and use Ctrl+C to stop. After editing allowedDomains restart PinchTab when no browser tasks are running.

Run `pinchtab server` with the explicit variables for a standalone installation. Use server mode for profile and instance management. The explicit strategy lets Lili start Chrome on demand. Upload is optional and requires `security.allowUpload`. Review the [upstream configuration](https://pinchtab.com/docs/config/) before granting additional access.

## Connect Lili

In an authorized chat, set `browser_url` to an address reachable from Lili, then call `manage_settings` with `{"action":"import_credential","credential":"browser_token"}`. This uses the private `browser.env` in the Lili service's working directory. It expects `PINCHTAB_TOKEN` and either `PINCHTAB_URL` or `PINCHTAB_CONFIG` pointing to a local loopback PinchTab config. When `browser.env` is absent, it uses `LILI_BROWSER_URL` and `LILI_BROWSER_TOKEN` in the working directory's private `.env`. Use mode 0600. The stored address must match the credential's endpoint before the import enables browsing. Settings → Browser remains available.

The same action imports `router_api_key`, `embedding_api_key`, and `stt_api_key` from the private `.env` when their corresponding base URL in that file matches the configured provider. Only the credential name goes through chat.

Changes apply without restarting Lili. Changing the address without supplying a new token clears the old token and disables browsing. Open a permitted site and verify its title before reporting that the connection works. Close only your test tab. Keep credentials out of replies and URLs. Telegram links use Lili's panel address.

## systemd

Use a separate service per installation. The Lili installer does not install PinchTab. Only perform host changes when authorized and running on the intended host. In isolated mode give the administrator the steps. Verify the pinned PinchTab Linux binary against the release checksum for the host architecture and install Chrome or Chromium. Create a dedicated service account with a writable private home, for example `sudo useradd --system --create-home --home-dir /var/lib/lili-browser --shell /usr/sbin/nologin lili-browser`. Put the JSON above in that home as config.json readable by that account. Generate a fresh 32-byte hex token privately. Put PINCHTAB_CONFIG=/var/lib/lili-browser/config.json and PINCHTAB_TOKEN with that value on separate lines in /opt/lili/browser.env, owned by root with mode 0600. Keep it separate from Lili's own .env. For a named instance such as work, use unique names like lili-browser-work for the account, home and unit, the actual installation directory and an unused loopback port. Never overwrite another installation's configuration.

Adjust the binary path to your installation.

```ini
[Unit]
Description=Lili PinchTab server
After=network.target

[Service]
User=lili-browser
EnvironmentFile=/opt/lili/browser.env
ExecStart=/usr/local/bin/pinchtab server
Restart=on-failure
PrivateTmp=true
UMask=0077

[Install]
WantedBy=multi-user.target
```

Save as /etc/systemd/system/lili-browser.service, protect the environment file with mode 0600, then run `sudo systemctl daemon-reload && sudo systemctl enable --now lili-browser`. Give each installation a distinct account, port, profile directory and token.

Verify `systemctl is-active lili-browser` and the connection from Settings → Browser. Never restart Lili to add the browser.

## Docker

Use the [upstream image](https://github.com/pinchtab/pinchtab#readme) pinned to a verified digest. Keep both containers on the same project-scoped bridge network. Compose creates this as the project default. For standalone Docker create a user-defined bridge instead of using the global default bridge. Set server.bind to 0.0.0.0 **inside the container only** and leave the port unpublished. Use the same JSON as above with `server.stateDir` set to `/data/state` and `profiles.baseDir` set to `/data/profiles`. The mounted config must be readable by the image's non-root user. Keep secrets out of the JSON. Set PINCHTAB_TOKEN privately on the Docker host. The Lili container does not need the Docker socket.

For the repository's Compose file, merge the service and volume below into the existing sections. Compose automatically creates the project network `<project>_default`. The existing lili service implicitly joins it. The example joins the same network explicitly. No network creation or change to lili is needed. If lili already uses a custom network, replace default with that network's Compose key. Only trusted containers should share it.

Set PINCHTAB_IMAGE to a verified digest, PINCHTAB_CONFIG to the absolute JSON path on the host and export PINCHTAB_TOKEN. Start only the new service with `docker compose up -d lili-pinchtab`.

```yaml
services:
  lili-pinchtab:
    networks: [default]
    image: "${PINCHTAB_IMAGE:?set a verified image digest}"
    environment:
      PINCHTAB_TOKEN: "${PINCHTAB_TOKEN:?set a private token}"
      PINCHTAB_CONFIG: /config/config.json
    volumes:
      - "${PINCHTAB_CONFIG:?set a config path}:/config/config.json:ro"
      - lili-pinchtab-data:/data
    shm_size: 1g
    restart: unless-stopped
volumes:
  lili-pinchtab-data:
```

For standalone Docker, with PINCHTAB_IMAGE set to your pinned image, run on the network used by your Lili container.

```sh
docker run -d --name lili-pinchtab --network "$LILI_NETWORK" \
  -e PINCHTAB_TOKEN -e PINCHTAB_CONFIG=/config/config.json \
  -v "$PINCHTAB_CONFIG:/config/config.json:ro" -v lili-pinchtab-data:/data \
  --shm-size=1g "${PINCHTAB_IMAGE:?set a verified image digest}"
```

Use `http://lili-pinchtab:9867` in Lili. Restrict browser egress to intended destinations. Never expose the control port to the Internet or mount the Docker socket. Use TLS across machines.

## Ownership and limitations

- PinchTab stores the Chrome profiles. Back up its private data together with Lili's browser-access files. Website expiration rules still apply.
- For one-off public browsing, use `browser.open` with `temporary: true` to launch a browser without a saved profile. PinchTab removes its temporary profile when that browser stops. Use the chat's saved browser for sign-ins or scheduled work. To reclaim an existing inactive profile, clear it in Settings → Browser. Clearing a saved profile also removes its sign-ins.
- Chats have personal profiles by default. Sharing a profile shares sign-ins and site data. An authorized scheduled run uses its own tabs in the same profile. The chat dock shows the chat and active scheduled runs as separate buttons. A shared profile provides the same sign-ins to each assigned chat. Each chat retains ownership of its own tabs. Telegram hands off to the signed-in web panel via a link. Taking over a job stops its automation.
- Lili allows two active profiles and four tabs per session. The server can impose a lower combined limit. Browsers close after 15 idle minutes by default. Change the default in Settings → Browser or with manage_settings and browser_idle_minutes. The live viewer and browser_sessions set_idle can override it for one open browser. Use 0 to keep the browser open until it is closed explicitly. An override lasts until that browser closes. Close active browsers before clearing an entire profile.
- Only tabs opened through Lili are assigned to a chat. External popups, private tabs, per-site clearing, a password vault and recording are unavailable. Complete sensitive steps manually. Never send passwords or card numbers to the model.

## What the model receives

For an authorized upload in an interactive chat, use an exact CSS selector for the file picker and either a current message attachment or a generated file from that chat's browser upload folder. Use the `upload_folder` action before generating the file, then use its filename as `workspace_file` with `upload`. The selector must identify exactly one file input. The selection uses the same PinchTab upload setting and 4 MiB limit as attachments. Review the page before submitting or publishing.

The first page observation in a turn contains page text and element references. Later observations can report just the changes. A full read restores context. Lili can group form edits with one final click or press Enter after filling the last field. If the document changes unexpectedly, the sequence stops. Earlier edits may already have taken effect.

On long pages, `find` searches the accessible document for up to four terms separated by `|`. It returns nearby lines and element references within a shared 6,000-character limit. Use a narrower term when results are clipped. The model sees the page origin and path. The `href` action checks a link destination without navigating. These addresses omit query strings and credentials, but paths and page text may still contain private information.

For menus and controls revealed on hover, Lili can point at a row by visible text. After navigation it can wait briefly for the current page to update without clicking again.

In interactive chats, `look` sends the current visible tab as a JPEG to the configured chat model. This requires image support and may include private information visible on the page. The frame is excluded from saved chat history and background review. Use manual control for sensitive steps. The separate `screenshot` action saves a file in the workspace.

## Browser actions

| Goal | Action |
| --- | --- |
| Find a control | Use `locate` with a short label in the page language. Inspect candidates before clicking. PinchTab 0.15.2 combines lexical matching with hashed features. It does not use Lili’s memory embedding service. |
| Read less | Use `read` with a CSS selector or `mode: interactive` for controls. Use `mode: visible` or `article` for text without references. These text modes also work with `open` and `find`. |
| Check a target | Use `inspect` with a ref and `text` set to `visible`, `enabled`, `checked` or `box`. Use `count` with a CSS selector. |
| Wait for a page | Use `wait_for` with a CSS selector, case-sensitive text, `gone:TEXT`, `content-loaded`, `ready-state` or `network-idle`. Prefer the expected control on pages that keep making requests. |
| Work inside a frame | Use `frame` with the iframe selector in `text`. Return with `main`. Use `handle_dialog` for a pending JavaScript dialog. |
| Check layout | Use `set_environment` with a `mobile`, `tablet` or `desktop` viewport. For an exact test size give both `width` and `height` in CSS pixels. This changes the active tab. |
| Diagnose problems | Use `network` for recent failures and `accessibility` for automated rule counts. Network diagnostics omit paths, query strings, headers and bodies. |
| Capture evidence | Normal `look` requests an image with matching controls and can fall back to image only. Use `look` or `screenshot` with a CSS selector to crop, or choose `full` or `annotated` mode. Large images can exceed capture limits. |

In interactive chats, `pdf` prints the active page into the workspace. Interactive chats and scheduled tasks with the browser tool can save downloads from their own tabs to `downloads/` in the workspace.

For direct HTTPS files on the same origin, `download` accepts a current link ref or an explicitly known export URL without a query string. PinchTab must have `security.allowDownload` enabled. Keep downloads disabled unless needed. For a visible download button, Lili clicks once and captures the original file from Chrome. This works with same-origin exports, signed URLs on the current site and blob downloads. The live viewer shows progress. Button downloads require a local managed Chrome instance on the same loopback network and filesystem. Run both services under the same account, or run Lili in host mode as root and keep PinchTab under its separate service account. The default `make browser` layout is detected automatically. For a custom layout, set `LILI_PINCHTAB_PROFILES_DIR` to the absolute PinchTab profiles directory in Lili’s environment. Keep the Chrome debugging port on loopback. The live viewer also uses this local Chrome connection to scroll inside panels under the pointer. A separate or remote PinchTab uses its built-in wheel behavior, which scrolls the top-level page. A separate or remote PinchTab remains usable for direct downloads. Taking control of the live viewer does not transfer downloads to your computer or the workspace. PinchTab controls redirects and network policy. Treat all downloads as untrusted. Lili keeps simple filenames for TXT, JPEG, PNG, PDF and SQLite files when the detected type matches. Other files get a generated `.bin` name. Existing files are never overwritten. Lili streams direct downloads into the workspace and does not ask PinchTab to retain a copy. Lili permits up to 100 MiB per download and 1 GiB total in the workspace downloads directory. PinchTab defaults to 20 MiB per file. Set its `security.downloadMaxBytes` to `104857600` and restart PinchTab if you need the full 100 MiB. PDF capture keeps its separate 8 MiB limit. Remove files in the workspace downloads directory to recover space.
