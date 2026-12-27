# Polaris Console

Optional web interface for one Polaris gateway. It runs in the browser, uses the
gateway's `/v1` API, and stores only the gateway address and the theme.
[`docs/CONSOLE.md`](../../docs/CONSOLE.md) explains how to serve it, which key it needs, and
which pages a key opens.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../../docs/assets/console-overview-dark.png">
  <img src="../../docs/assets/console-overview-light.png" alt="The overview page of the console with sample data">
</picture>

## Run

This needs Node 22.22.2, 24.15, or 26, or a newer release of these lines.

```bash
npm ci
npm run dev          # http://localhost:5173
```

Enter the address of a gateway and a key, or leave the key empty if the gateway runs without
authentication. A gateway with the default settings accepts pages from `localhost`.

## Build

```bash
npm run build        # static files in dist/, for any static host
```

`make build-console` and the two Dockerfiles build it for the ways of serving that the guide
names.

## Layout

```
src/
  api/         requests, retries, and exact amounts in nano-USD
  components/  shell, dialogs, tables, and other shared parts
  design/      tokens.css (colors, light and dark) and base.css
  panels/      one file for each page
  state/       connection, theme, and browser storage
  viz/         charts
```

All requests go through the [TypeScript SDK](../../sdk/typescript). `tsconfig.json`
points to its source, so the SDK does not have to be built first.

## Check

```bash
npm run typecheck
npm test             # against a fake gateway
npm run build
```
