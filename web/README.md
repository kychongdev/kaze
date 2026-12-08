# Kaze dashboard

The web interface of Kaze: React, TypeScript, Vite, Tailwind and shadcn/ui.
`DESIGN.md` says how it should look and feel.

## Working on it

Start the API first (`make run` in the repository root, with
`KAZE_PUBLIC_URL=http://localhost:5173` in `.env`), then:

```bash
npm install
```

```bash
npm run dev
```

The dashboard is on http://localhost:5173. Requests to `/api` are passed on
to `kaze server` on port 8080, so the browser sees one origin, as it does in
production.

## Commands

| Command | What it does |
|---|---|
| `npm run dev` | Serve the dashboard with live reload |
| `npm run build` | Type-check and build into `dist/` |
| `npm run lint` | Lint |
| `npm run format` | Format the code. `npm run format:check` only checks it |
| `npm test` | Unit tests |
| `npm run generate` | Rewrite `src/api/schema.d.ts` from `../api/openapi.yaml` |

`make build` in the repository root builds the dashboard and puts it into
the `kaze` binary.

## Where things are

- `src/pages`: one file per screen.
- `src/features`: the larger parts of a screen: the log viewer, the
  terminal, the "add server" dialog, the editor for what a user may do.
- `src/components`: shared pieces; `src/components/ui` holds the shadcn
  components (`npx shadcn@latest add <name>`).
- `src/api`: the API client. `schema.d.ts` is generated: never edit it.
- `src/router.tsx`: every address of the dashboard.
