# Security

## Reporting

Please open a private security advisory on GitHub instead of a public issue.

## Trust model

`home-presence` has no login of its own. The dashboard and the read-only API are
meant for a trusted LAN or tailnet.

- Do not expose port 8080 to the internet.
- If the network is not fully trusted, set `API_TOKEN` and keep the dashboard
  behind a reverse proxy or VPN. The token protects the mutating endpoints.
- Bind the published port to a private address when possible.

## Secrets

- The router Network Settings Password is read from `ROUTER_PASSWORD` or
  `ROUTER_PASSWORD_FILE`. Never commit it. `.env` is ignored.
- The SQLite database stores the router's `sysauth` session cookie. Treat
  `data/` as sensitive: keep the directory at mode 0700 and the database at
  mode 0600. The process sets a restrictive umask when it creates them.
- The router's HTTPS certificate is verified against the bundled Verizon Fios
  root CA. `ROUTER_CA_CERT` can replace it.

## Supported versions

The latest release is supported. This project talks to an undocumented router
API, so a firmware update can break it without notice.
