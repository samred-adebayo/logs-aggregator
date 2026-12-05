# logs-aggregator

See what the apps on my VPS are doing without logging into the VPS.

## Why

When something goes wrong with an app on my server, I have to SSH in and dig through its logs. I want the logs to come to me instead: collected from every app I deploy there, and readable from another app.

## What it does

- Collects the logs of the apps running on my VPS, whichever apps I deploy.
- Gets them off the server safely.
- Lets me read them from another app: follow them live, and look back at what happened.

## Not yet

- Alerts and notifications
- More than one server
- Metrics and traces (logs only)

## Status

Early. A learning project in Go: I write the code, with ghostrider's Tutor teaching (learn mode). Big decisions are recorded in `docs/adr/`.
