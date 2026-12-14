# Lili Agent (لیلی) — a self-hosted AI companion for Telegram and the web

Tell Lili about your day, talk through an idea, or ask for help with a task. Pick up the same conversation on Telegram or the web. Lili can remember your preferences, learn reusable skills, work with files and voice notes, browse websites, and run scheduled tasks while you’re away.

[Install on Linux](#install-on-a-linux-server) · [Docker](#install-with-docker) · [Web panel](docs/screenshots/chat-whiteboard.webp) · [MIT License](LICENSE)

<table>
  <tr>
    <td align="center" width="33%"><a href="docs/demos.md#chat"><img src="docs/screenshots/preview-chat.png" alt="Play chat demo" width="300"><br>Chat</a></td>
    <td align="center" width="33%"><a href="docs/demos.md#voice-and-files"><img src="docs/screenshots/preview-voice.png" alt="Play voice demo" width="300"><br>Voice</a></td>
    <td align="center" width="33%"><a href="docs/demos.md#skills"><img src="docs/screenshots/preview-skills.png" alt="Play skills demo" width="300"><br>Skills</a></td>
  </tr>
  <tr>
    <td align="center" width="33%"><a href="docs/demos.md#scheduled-alerts"><img src="docs/screenshots/preview-monitor.png" alt="Play alerts demo" width="300"><br>Alerts</a></td>
    <td align="center" width="33%"><a href="docs/demos.md#whiteboard"><img src="docs/screenshots/preview-eclipse.png" alt="Play diagrams demo" width="300"><br>Diagrams</a></td>
    <td align="center" width="33%"><a href="docs/demos.md#live-browser"><img src="docs/screenshots/preview-live-browser.png" alt="Play browser demo" width="300"><br>Browser</a></td>
  </tr>
</table>

Lili is under active development.

## Install on a Linux server

On a server with systemd, run:

```sh
bash -c '
  lili_tmp=$(mktemp -d /tmp/lili-install.XXXXXXXX) &&
  curl -fL https://github.com/onionj/lili-agent/releases/latest/download/install.sh -o "$lili_tmp/lili-install.sh" &&
  sudo bash "$lili_tmp/lili-install.sh"
'
```

The installer starts with the default instance on a fresh server. If Lili is already installed, enter an existing instance name to update it or a new name to create a separate instance. New installs ask for your model, API endpoint and key. For Telegram, enter your bot token and numeric Telegram user ID. If the server needs a proxy to reach Telegram, set `TELEGRAM_PROXY_URL` in the installer or instance `.env` (for example, `socks5h://127.0.0.1:1080`). HTTP, HTTPS and SOCKS5 proxies support optional URL-encoded credentials. Restart the service after editing the file. With Docker, use an address reachable from the container and recreate the container.

Choose the panel address during setup. Keep `127.0.0.1:8085` for access from the server, an SSH tunnel or a reverse proxy. Choose `0.0.0.0:8085` to listen on all IPv4 interfaces.

If Nginx already handles HTTPS, answer no to Certbot and enter the external URL (such as `https://lili.example.com`) at the **Panel URL** prompt. For Docker, set `HOST_URL` in the instance’s environment. For an SSH tunnel, use its local port, such as `http://localhost:9876`.

For HTTPS served directly by Lili, install Certbot with your OS package manager, point a domain at the server, and make TCP port 80 available for certificate validation. Answer yes to HTTPS and enter the domain and email. If you answer yes without Certbot, setup stops with an error. Choose no to finish setup without requesting a certificate, then enable HTTPS later using the configuration command below. Once HTTPS is enabled, open `https://your-domain:8085` with your chosen port and allow that port through your firewall for remote access.

For a fresh install, the installer generates an admin password, a JWT signing key, and separate Swagger credentials for `/docs/index.html`. Find the credentials in `/opt/lili/.env` for the default instance.

### Change settings

Download the latest installer and open the configuration prompts for the installed instance.

```sh
bash -c '
  lili_tmp=$(mktemp -d /tmp/lili-install.XXXXXXXX) &&
  curl -fL https://github.com/onionj/lili-agent/releases/latest/download/install.sh -o "$lili_tmp/lili-install.sh" &&
  sudo bash "$lili_tmp/lili-install.sh" --configure
'
```

### Update Lili

Download the latest installer and run it again. The update reuses the existing configuration and data.

```sh
bash -c '
  lili_tmp=$(mktemp -d /tmp/lili-install.XXXXXXXX) &&
  curl -fL https://github.com/onionj/lili-agent/releases/latest/download/install.sh -o "$lili_tmp/lili-install.sh" &&
  sudo bash "$lili_tmp/lili-install.sh"
'
```

For a named instance, add `--instance NAME` to the `sudo bash` command.
The installer tracks instance paths in `/opt/lili-agent-instances`. Each instance keeps its configuration and data in its own installation directory.

New systemd installs default to **Host** access. Lili runs as root, and its file tool accepts absolute paths. If Safety is enabled, deleting a path outside the workspace requires approval. **Isolated** uses a dedicated service account with systemd filesystem restrictions and keeps the file tool inside the workspace.

Choose an access mode in setup or `--configure`, or pass `--access host` or `--access isolated`. Updates keep the existing service identity. If your current Host installation still runs under a service account, explicitly choose `host` to switch it to root.

## Install with Docker

On a server with Docker, replace `vX.Y.Z` with a published image tag and download its configuration template into a new directory.

```sh
LILI_VERSION=vX.Y.Z
mkdir lili && cd lili &&
  curl -fL "https://raw.githubusercontent.com/onionj/lili-agent/${LILI_VERSION}/.env.example" -o .env &&
  chmod 600 .env
```

Set `INITIAL_ADMIN_PASS` in `.env` (generate one with `openssl rand -hex 16`), set a separate `JWT_SECRET` (use `openssl rand -hex 32`), and enter your model settings. Run the published image with the tag for the version you want.

```sh
docker run -d --name lili --restart unless-stopped --init \
  --security-opt no-new-privileges:true --env-file .env \
  -e SERVER_ADDRESS=0.0.0.0:8085 -e LILI_DATA_DIR=/data \
  -p 127.0.0.1:8085:8085 -v lili-data:/data \
  "ghcr.io/onionj/lili-agent:${LILI_VERSION}"
```

Open [the local panel](http://127.0.0.1:8085) and sign in as `admin` with the password you set. The named volume `lili-data` holds your data. For public HTTPS, put a reverse proxy in front of the container.

### Build with Docker Compose

From a checkout, copy `.env.example` to `.env`, run `chmod 600 .env`, and set the same credentials and model settings. Then run:

```sh
docker compose up -d --build
```

With Compose, set `LILI_BIND_ADDRESS` and `LILI_PORT` in `.env` to change the host bind address or port.

Lili runs as root **inside the container** by default. Absolute paths refer to the container filesystem and any volumes you mount. For a new non-root installation, pass `--user 10001:10001` to `docker run` or set `LILI_CONTAINER_USER=10001:10001` in the Compose `.env`. Set `LILI_ACCESS_MODE=isolated` to confine the file tool to the workspace.

## Optional live browser

Lili can navigate sites and check results on its own. If a site requires a login, you can sign in directly in the live browser. [Connect PinchTab locally, with systemd or with Docker](docs/browser.md).

## Local development

Install Go 1.26+, Make, and templ (`go install github.com/a-h/templ/cmd/templ@v0.3.833`). Prepare `.env` as above, then run from the repository root:

```sh
make run        # Start the local panel at http://127.0.0.1:8085
make runtest    # Regenerate templates and run the Go tests
make testcover  # Generate coverage and open the HTML report
make build      # Build the binary in dist/lili-agent
```
