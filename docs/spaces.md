# Manage Spaces

A Space hosts apps and services. These commands use the account signed in
with `nan auth login`, even if `NAN_TOKEN` is set. Check the session and the
target Space first.

```bash
nan auth status --json
nan spaces ls
nan spaces catalog
nan spaces show demo
nan spaces usage demo
```

Use the exact slug or numeric ID from `nan spaces ls` for `show`, `usage`,
`resize` and `rm`. The catalog displays the available paid tiers and their
monthly prices for this account. Usage compares allocated resources with
the Space limits.

## Create a Space

Choose a slug of 1–20 lowercase letters, digits or dashes, beginning with
a letter and ending with a letter or digit. Choose one of the following options.

- `--free` claims the included Basic subscription if eligible. The platform
  checks eligibility when the claim is submitted. The CLI never switches a
  failed claim to paid checkout.
- `--tier basic`, `--tier medium` or `--tier large` starts a **paid** Stripe
  checkout, even when a free Basic Space is available. If the slug belongs to
  a canceled Space, use its current tier to reactivate it.

```bash
nan spaces create demo --free --dry-run
nan spaces create demo --free

nan spaces create staging --tier medium --dry-run
nan spaces create staging --tier medium
```

For paid checkout, open the printed link in your browser and finish payment.
Treat the URL as private. Keep it out of chats and shared logs. Check
`nan spaces show staging` for activation before deploying. Starting checkout
can leave a pending Space even if you close the payment page.

## Change the tier

```bash
nan spaces usage demo
nan spaces resize demo --tier medium --dry-run
nan spaces resize demo --tier medium
```

Changing an active Space's tier can charge your payment method immediately.
The displayed price is the monthly rate. Stripe prorates the change, and
moving off Basic removes any free Basic discount. A downgrade must accommodate
the resources already in use. If the result is uncertain, check the Space
and your billing settings before retrying.

## Delete a Space

```bash
nan spaces rm demo --dry-run
nan spaces rm demo
```

**Deletion immediately destroys apps and stored data without a refund.**
Back up anything you need first. Check the subscription in Settings > Billing.
To keep using the Space until the end of the paid period, cancel its renewal
there instead.

## Scripts

`--dry-run` previews a change. It can read account data and prices, but creates
no checkout and changes no resources. A preview never guarantees acceptance
by the platform. Interactive changes prompt for confirmation. Use `--yes` to
confirm a reviewed change in a script or with `--json`. A preview still wins
if both `--dry-run` and `--yes` are present. The JSON preview includes
`"dry_run": true`, an action and the expected impact.

```bash
nan spaces ls --json
nan spaces show demo --json
nan spaces resize demo --tier medium --dry-run --json
```

On success, `--json` prints one JSON document. Lists are arrays. The free claim
returns Space details. Paid checkout returns `spaceId` and a private `checkoutUrl`
and still needs browser payment. Resize returns the Space ID, slug, tier and
status. Deletion returns `id`, `slug` and `deleted`. Errors go to stderr with
a nonzero exit status. Check that status before parsing stdout.
