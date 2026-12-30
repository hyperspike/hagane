# The licence

Hagane is open source, under the Apache License 2.0 (`LICENSE`). It doesn't need a licence key, and by default it doesn't enforce one: there's no trial, no seat limit, and it never turns read-only for its licence.

## Turning enforcement on

Enforcement is for a deployment that wants the licence-key machinery: a trial, seats and an expiry. Set this on every `hagane serve` process:

```
HAGANE_LICENCE_ENFORCE=1
```

- The setting is stored with the cell, so the seat limit holds on every path, the CLI's included. Each process sets it within an hour of starting, so give every replica the same value.
- Turning it on starts the 30-day trial then, not at the first `hagane migrate`.
- Turning it off (unset, or anything but `1`) puts the cell back in the `off` state at once. An installed licence is still shown, but it limits nothing.
- `hagane licence status` says `enforcement: off` while it is off.

The rest of this page is about a cell that enforces its licence. Hagane checks the licence on its own server, without calling out ([design](../design/shipping.md), §3).

## The states

| State | When | What happens |
|---|---|---|
| Off | enforcement isn't on (the default) | nothing: no trial, no seat limit, never read-only, whatever licence is installed |
| Trial | enforcement on, no licence installed, for 30 days from when enforcement was turned on | everything works; enterprise owners see a banner counting down |
| Licensed | the licence has started and has more than 30 days left | nothing |
| Expiring | the licence's last 30 days | owners see a banner |
| Grace | the 30 days after it expires | everything still works; owners see a banner, and the `HaganeLicenceEnding` alerts fire |
| Expired | after the grace, or after the trial | **read-only**: reads, clones, pulls, sign-in, sign-out, revocation and org export work; nothing else writes |

A licence that hasn't started yet counts as none.

## Installing a licence

Run this where `hagane serve` runs, with its environment (`HAGANE_DATABASE_URL`):

```
hagane licence install hyperspike.lic
hagane licence install - < hyperspike.lic
```

- It verifies the file, then installs it for every replica. Each replica sees it within a minute.
- Installing the same file again changes nothing.
- A file issued before the one installed is refused, so a stale copy can't replace a renewal. `--force` installs it anyway.
- It's audited as `licence.installed` in every enterprise's log.

**On Kubernetes,** keep the licence in a Secret and set `HAGANE_LICENCE_FILE` to its mounted path. Every replica installs it at start and every hour, so rotating the Secret installs the renewal.

## Seeing where it stands

```
$ hagane licence status
state: valid
licence: Acme Corp (5f0c…), 2027-01-01 to 2028-01-01
seats: 412 of 500 used
```

- `--json` gives the same as JSON.
- Enterprise owners see it under Enterprise settings › Licence, and through `GET /api/v1/enterprises/{enterprise}/licence`.
- The metrics:
  - `hagane_licence_state{state}`;
  - `hagane_licence_ends_timestamp_seconds`;
  - `hagane_licence_seats` and `hagane_licence_seats_used`.
- The example alerts are in `deploy/observability/hagane-rules.yaml`:
  - `HaganeLicenceEnding` (30 days);
  - `HaganeLicenceEndingSoon` (7 days to read-only);
  - `HaganeLicenceReadOnly`;
  - `HaganeLicenceSeats` (90%).

## Seats

A seat is an active person: a user who isn't deactivated (by SCIM) or deleted. Bots and agents take no seat.

When every seat is taken, Hagane refuses new people. It refuses on every path:
- **SCIM:** a create, or a reactivation, gets 403, with "the licence's N seats are taken" for the IdP's admin. It's audited as `licence.seat.refused`.
- **First sign-in:** someone signing in for the first time is turned away with the same reason. It's audited as `auth.login.failed`, reason `no_seat`.
- **The CLI:** `hagane enterprise-owner` fails.

Everyone already active keeps working. Deactivating someone frees their seat at once. With enforcement off, or in a trial with no licence ever installed, there's no limit.

## Clocks and tampering

- Hagane remembers the latest time it has seen, so turning the server's clock back doesn't undo an expiry.
- Every replica verifies the installed licence again every hour. A licence whose database row was changed by hand counts as none.
