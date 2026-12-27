# The licence

Hagane checks its licence on its own server, without calling out ([design](../design/shipping.md), §3).

## The states

| State | When | What happens |
|---|---|---|
| Trial | no licence installed, for 30 days from the first `hagane migrate` | everything works; enterprise owners see a banner counting down |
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

Everyone already active keeps working. Deactivating someone frees their seat at once. In a trial with no licence ever installed, there's no limit.

## Clocks and tampering

- Hagane remembers the latest time it has seen, so turning the server's clock back doesn't undo an expiry.
- Every replica verifies the installed licence again every hour. A licence whose database row was changed by hand counts as none.
