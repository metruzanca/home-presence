# Home Presence

A small Go service that learns when the people in a house leave and come home,
and predicts when they will be back. It reads the station table of a Verizon
FiOS CR1000A router, so presence is real Wi-Fi association state, not a ping
guess.

A single static binary in a container, with SQLite for history. Small
enough for a Raspberry Pi Zero, and it runs anywhere Docker and Go do.

## How it works

**Presence.** Every poll reads `/cgi/cgi_owl.js` from the router. That response
contains `known_device_list` and `dump_toplogy_station_info`, which has one
record per associated station with an `online` flag, band, signal, and link
rate. A device is online while its station record exists and reports online.

A departure is only recorded after the device has been offline for
`GRACE_OFF` (5 minutes by default), so a brief Wi-Fi sleep does not count. The
recorded departure time is the last poll where the device was seen, not the
end of the grace period. Only state changes are written to SQLite.

A person is home when their phone is online. Only phones count toward presence.
Laptops, TVs, tablets, and other devices can be assigned for display, but they
never change home or away.

**Routines.** Presence is turned into a "probability home" curve per cycle key
at 5-minute resolution, weighted toward recent weeks (3-week half-life) and
smoothed. A key is a weekday plus an optional week position in a repeating
cycle. Days are clustered into day types by curve similarity, so the model
discovers "workday", "early Friday", and "weekend" from data rather than
assuming Monday to Friday.

A rotating schedule longer than a week, such as alternating working and free
weekends, is detected automatically. The detector asks whether cycle keys
predict held-out days better than a plain weekly model, so a single unusual day
does not turn into a fake cycle. Detection needs at least three full cycles and
is applied only at medium or high confidence. Each person can also be forced to
a manual cycle of one to four weeks, or set to weekly only. The anchor date
only controls the Week A/Week B labels; the learned behavior is unchanged by
phase.

Departure and return estimates come from the observed episodes, using a
weighted median and MAD. This is what makes the model ignore the shifts you do
not want it to learn:

- A day off produces no departure, so it cannot drag the departure estimate.
- A single late day is one outlier in a median, and is usually excluded from a
  block when it is more than 90 minutes off.
- Cycle-key history wins when there are at least 3 samples, so an early Friday
  is predicted as an early Friday without splitting the whole week, and the
  working weekend is not diluted by the free weekend.
- Older weeks decay, so a persistent schedule change takes over gradually
  while a one-off change fades.

Days off and exceptions can be marked on a person's page. A **scheduled day
off** repeats on every occurrence of its cycle key, which suits alternating
Fridays off or a regular rest day. A **one-off exception** covers one date, for
a sick day, a moved shift, or travel. Both are left out of the cycle curves,
day type clustering, episode stats, and forecasts. Marking is most useful early,
before there is enough history for a single unusual day to fade on its own.

**Predictions.** When someone leaves, two estimates are blended: the usual
return time for that weekday and day type, and the departure time plus the
usual absence duration. The result includes a p20 to p80 range and a confidence
level. If the range has passed and they are still out, the estimate switches to
the later-return distribution and the dashboard says they are running late.

Predictions are stored when they are made and scored when the person returns,
so each person's page reports the average error over recent returns.

**History and events.** The History tab is the household event log. It records
every person's arrivals and departures, predicted returns, late returns, and
new devices. Presence history is backfilled from existing intervals on start,
so the page is useful immediately.

Once a person's routine is built, two predictive events are added:

- **Due home soon** fires when the predicted return is within
  `RETURN_SOON_LEAD`.
- **Late** fires when the person is still away `LATE_WINDOW` after the upper
  edge of the predicted return window.

Each predictive event is recorded once per away episode. False positives are
expected while routines are imperfect.

The optional ntfy publisher routes events by topic:

- `home-all` receives every event except late returns.
- `home-<name>` receives that person's events, including late returns.
- `home-new` receives new device events.

ntfy creates a topic on first publish, and the bundled `home-*` ACL already
covers the generated names. Late events deliberately stay out of `home-all`.

## Local demo

No router needed. The demo seed creates two people, their phones, and eight
weeks of realistic history with days off, late days, and weekend errands.

```sh
mise run run-mock
# http://localhost:8080
```

The mock keeps moving through the schedule, so you can watch state changes and
predictions update.

## Configuration

All settings are environment variables.

| Variable | Default | Meaning |
| --- | --- | --- |
| `ROUTER_URL` | `https://192.168.1.1` | Router base URL. Use the IP, not `mynetworksettings.com` |
| `ROUTER_PASSWORD` | required | Network Settings Password from the router sticker |
| `ROUTER_PASSWORD_FILE` | | Read the password from a file instead |
| `ROUTER_USER` | `admin` | The router UI has no username field, leave this |
| `ROUTER_CERT_NAME` | `mynetworksettings.com` | Name to verify in the router certificate |
| `ROUTER_CA_CERT` | embedded | Override the bundled Verizon Fios root CA |
| `ROUTER_INSECURE_TLS` | `false` | Skip certificate verification (not recommended) |
| `HTTP_ADDR` | `0.0.0.0:8080` | Listen address |
| `DB_PATH` | `data/tracker.db` | SQLite file |
| `TZ` | `UTC` | Timezone for routines and display |
| `POLL_INTERVAL` | `30s` | Router poll interval, minimum 5s |
| `GRACE_OFF` | `5m` | Offline time before a departure counts |
| `MIN_EPISODE` | `20m` | Trips shorter than this are ignored by the model |
| `HISTORY_DAYS` | `120` | Days of interval history kept, pruned daily |
| `API_TOKEN` | empty | Bearer token required for mutating endpoints |
| `LATE_WINDOW` | `15m` | Grace after the expected return window before a late event |
| `LATE_AFTER` | `15m` | Alias for `LATE_WINDOW` |
| `RETURN_SOON_LEAD` | `15m` | How far before the predicted return to emit `Due home soon` |
| `NOTIFY_EARLY_LATE` | `true` | Record low-confidence late events |
| `NOTIFY_NEW_DEVICES` | `true` | Record every new device |
| `DASHBOARD_URL` | empty | Base URL for click links in push notifications |
| `NTFY_URL` | empty | ntfy base URL, for example `http://ntfy:2586` |
| `NTFY_TOPIC_PREFIX` | `home` | Prefix for generated topics: `home-all`, `home-<name>`, `home-new` |
| `NTFY_USER` | empty | ntfy user for basic auth |
| `NTFY_PASSWORD` | empty | ntfy password |
| `NTFY_PASSWORD_FILE` | | Read the ntfy password from a file |
| `NTFY_EARLY` | `false` | Also push early late estimates |
| `NTFY_INTERVAL` | `10s` | Delivery and retry interval |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `DEV_MOCK` | `false` | Use the synthetic router |
| `DEV_SEED` | `false` | Seed demo people and history |

## Run with Docker

```sh
cp .env.example .env
$EDITOR .env            # set ROUTER_PASSWORD and TZ
mkdir -p data
docker compose up -d
```

The example compose binds to `127.0.0.1:8080`, so only the local machine can
reach the dashboard. To use it from another device on a trusted LAN or
tailnet, change the port mapping to `8080:8080` or bind a specific address.

The image is `scratch` plus a CA bundle. No shell, no package manager. The
container runs as `${PUID:-1000}:${PGID:-1000}`, so those values must match the
owner of `./data`. For a 32-bit Raspberry Pi, cross-build with:

```sh
PLATFORM=linux/arm/v6 mise run image
docker compose up -d --no-build
```

Without Compose:

```sh
docker run -d --name home-presence --restart unless-stopped \
  --env-file .env -e DB_PATH=/data/tracker.db \
  -p 127.0.0.1:8080:8080 -v "$PWD/data:/data" \
  --user "$(id -u):$(id -g)" home-presence:latest
```

## First run

1. Open `http://localhost:8080/settings` and add each person.
2. Open `/devices`. Only devices this service has seen online are listed.
   Give each phone an owner, set its kind to `phone`, and tick `presence`. Save.
3. Assign laptops, desktops, servers, consoles, TVs, and other devices to a
   person if you want them shown. They are display-only and never affect
   presence.
4. Predictions start after the first complete day and improve over the first
   month. Early estimates are marked as learning and can move a lot.
5. The History tab records arrivals, departures, predicted returns, late
   returns, and new devices. Predictive events start once a routine is built.

If a phone rotates its private Wi-Fi address, it shows up as a new device.
Assign the new MAC to the same person; history stays with the person, not the
MAC.

## API

Read-only endpoints need no credentials. Mutating endpoints require
`Authorization: Bearer $API_TOKEN` when `API_TOKEN` is set.

| Method | Path | Description |
| --- | --- | --- |
| GET | `/api/state` | Current people, devices, predictions, router health |
| GET | `/api/events` | Event history, newest first |
| GET | `/api/events/count` | Unread event count |
| POST | `/api/events/read-all` | Mark all events read |
| POST | `/api/events/{id}/read` | Mark one event read |
| GET | `/api/notifications` | Alias for `/api/events` |
| GET | `/api/notifications/count` | Alias for `/api/events/count` |
| GET | `/api/people/{id}/routines` | Learned cycle, day types, blocks, medians, day markers |
| GET | `/api/people/{id}/predictions` | Stored predictions and scores |
| POST | `/api/people` | `{"name":"Alice","color":"#5b8def"}` |
| POST | `/api/people/{id}/markers` | `{"kind":"oneoff","day":"2026-12-04","note":"sick day"}` |
| DELETE | `/api/people/{id}/markers/{markerID}` | Remove a day marker |
| POST | `/api/devices/{mac}` | `{"person_id":1,"kind":"phone","presence":true}` |
| GET | `/healthz` | 200 when the last poll succeeded |
| GET | `/metrics` | Prometheus text metrics |

```sh
curl -s http://localhost:8080/api/state | jq '.people[] | {name, state, return}'
```

## Data and storage

SQLite, WAL mode, one connection. Tables:

- `devices`: last known metadata and current online state.
- `device_intervals`: online/offline spans per MAC.
- `person_intervals`: home/away spans per person.
- `day_markers`: scheduled and one-off days excluded from training and forecasts.
- `predictions`: made and resolved return estimates.
- `poll_log`: last week of poll results, used by `/healthz`.

Intervals are stored, not samples. A phone that comes and goes twice a day adds
about 8 rows per day, so a year of two people is a few thousand rows.

Back up by copying `data/tracker.db` while the service is stopped, or use
`sqlite3 data/tracker.db ".backup /somewhere/tracker.db"` while it runs.

## Troubleshooting

**Check router reachability and TLS without logging in:**

```sh
./bin/home-presence -probe     # or: docker exec home-presence /home-presence -probe
```

It prints the router's login state and whether the bundled CA verified.

**Router login is throttled or the web UI logs out.** The router allows 10
concurrent admin sessions, expires idle sessions after 10 minutes, and throttles
rapid logins. A burst of test logins returns 403 with `"flag": 2`; wait a few
minutes. The collector logs in once and reuses the `sysauth` cookie, which is
persisted in the database, so restarts do not force a new login. Signing in can
end an open router admin page in a browser; close it while testing.

**Nobody is ever home.** Check `/devices`: the phone must be online, assigned to
a person, kind not `infra`, and `presence` ticked. Then check `/healthz` and the
last poll age.

**Presence flaps.** Raise `GRACE_OFF` to `10m`. Phones that drop Wi-Fi in deep
sleep are the usual cause.

**Dashboard shows a device you do not recognize.** It is a new MAC, often a
privacy address. Assign or ignore it.

## Development

Tasks live in `mise.toml`:

```sh
mise tasks          # list them
mise run test
mise run vet
mise run build                          # native binary
PLATFORM=linux/arm/v6 mise run image    # cross-build for a Pi
```

The router parser is tested against a fixture that mirrors the real
`cgi_owl.js` shape, including device names containing braces and `);`. The
routine engine is tested with eight weeks of synthetic history that includes a
day off, a late return, a late departure, and an early Friday.

## Security

The dashboard is meant for a trusted LAN or tailnet. It has no login of its
own. Do not expose port 8080 to the internet. If the network is not fully
trusted, set `API_TOKEN` and put the dashboard behind a reverse proxy or VPN.

The router password is read from `ROUTER_PASSWORD` or
`ROUTER_PASSWORD_FILE`. Never commit it. The SQLite database stores the
router's session cookie, so treat `data/` as sensitive; the process creates it
with a restrictive umask.

See `SECURITY.md` for the reporting process.

## Disclaimer

Not affiliated with or endorsed by Verizon. The router API is undocumented and
can change with a firmware update.

## License

MIT. See `LICENSE` and `NOTICE.md`.
