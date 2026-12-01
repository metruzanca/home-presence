# Notices

## Verizon Fios root certificate

`internal/router/fios_root_ca.pem` is the public root certificate used by
Verizon Fios routers (`CN=Verizon Fios Root CA`). It is a certificate, not a
private key, and it is the same on every CR1000A. It is bundled so certificate
verification works out of the box.

Source: the certificate is also distributed by
[Brishen/verizon_router_client](https://github.com/Brishen/verizon_router_client)
under the MIT license.

## Icons

The interface uses [Lucide](https://lucide.dev) icons, which are ISC licensed,
through the Go package
[`github.com/dimmerz92/go-lucide-icons`](https://github.com/dimmerz92/go-lucide-icons)
(MIT). The home icon is also used as the favicon.

## Go dependencies

Runtime dependency licenses are declared by each module in `go.mod`. The main
runtime dependencies are `modernc.org/sqlite` (BSD-3-Clause) and
`github.com/dimmerz92/go-lucide-icons` (MIT).

## Trademarks

Verizon, Fios, and CR1000A are trademarks of Verizon. This project is not
affiliated with or endorsed by Verizon.
