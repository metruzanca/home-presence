# Notices

## Verizon Fios root certificate

`internal/router/fios_root_ca.pem` is the public root certificate used by
Verizon Fios routers (`CN=Verizon Fios Root CA`). It is a certificate, not a
private key, and it is the same on every CR1000A. It is bundled so certificate
verification works out of the box.

Source: the certificate is also distributed by
[Brishen/verizon_router_client](https://github.com/Brishen/verizon_router_client)
under the MIT license.

## Go dependencies

Runtime dependency licenses are declared by each module in `go.mod`. The main
runtime dependency is `modernc.org/sqlite`, which is BSD-3-Clause.

## Trademarks

Verizon, Fios, and CR1000A are trademarks of Verizon. This project is not
affiliated with or endorsed by Verizon.
