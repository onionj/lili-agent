# Lili Agent (لیلی)

Lili is a self-hosted AI assistant for Telegram and the web, available in English and Persian. Send it a file or voice note, ask it to research a question, or set a reminder. Lili is under active development. [MIT License](LICENSE)

## Install on a Linux server

On a server with systemd, run:

```sh
curl -fL https://github.com/onionj/lili-agent/releases/latest/download/install.sh -o install.sh &&
  sudo bash install.sh
```

The installer sets up the service and asks for your model, API endpoint and key. For Telegram, enter your bot token and numeric Telegram user ID.

Choose the panel address during setup. Keep `127.0.0.1:8085` for access from the server, an SSH tunnel or a reverse proxy. Choose `0.0.0.0:8085` to listen on all IPv4 interfaces.

For HTTPS, install Certbot with your OS package manager, point a domain at the server, and make TCP port 80 available for certificate validation. Answer yes to HTTPS and enter the domain and email. If you answer yes without Certbot, setup stops with an error. Choose no to finish setup without requesting a certificate, then enable HTTPS later using the configuration command below. Once HTTPS is enabled, open `https://your-domain:8085` with your chosen port and allow that port through your firewall for remote access.

For a fresh install, the installer generates an admin password, a JWT signing key, and separate Swagger credentials for `/docs/index.html`. Find the credentials in `/opt/lili/.env` for the default instance.

### Change settings

Download the latest installer and open the configuration prompts for the installed instance.

```sh
curl -fL https://github.com/onionj/lili-agent/releases/latest/download/install.sh -o install.sh &&
  sudo bash install.sh --configure
```

### Update Lili

Download the latest installer and run it again. The update reuses the existing configuration and data.

```sh
curl -fL https://github.com/onionj/lili-agent/releases/latest/download/install.sh -o install.sh &&
  sudo bash install.sh
```

For a named instance, add `--instance NAME` to the `sudo bash` command.

## Docker Compose

From a checkout, copy `.env.example` to `.env` and run `chmod 600 .env`. Before the first start, set a unique `INITIAL_ADMIN_PASS` (generate one with `openssl rand -hex 16`), a separate `JWT_SECRET` (use `openssl rand -hex 32`), and your model settings. Then run:

```sh
docker compose up -d --build
```

Open [the local panel](http://127.0.0.1:8085). Compose keeps data in the `lili-data` volume. To publish on other interfaces or change the host port, set `LILI_BIND_ADDRESS` and `LILI_PORT` in `.env`. For public HTTPS, you can put a reverse proxy in front of the container.

## Local development

Install Go 1.26+, Make, and templ (`go install github.com/a-h/templ/cmd/templ@v0.3.833`). Prepare `.env` as above, then run from the repository root:

```sh
make run        # Start the local panel at http://127.0.0.1:8085
make runtest    # Regenerate templates and run the Go tests
make testcover  # Generate coverage and open the HTML report
make build      # Build the binary in dist/lili-agent
```
