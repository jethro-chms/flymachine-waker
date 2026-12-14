# flymachine-waker

Keep a Fly.io Machine stopped while it has nothing to do, and wake it in time
for the work its app has scheduled.

- [`client/`](client/) — the agent that runs inside the app's Fly image.
- [`server/`](server/) — the waker, a Cloudflare Worker.

See [DESIGN.md](DESIGN.md) for how the two fit together, the API and the
configuration.

## License

Apache License 2.0; see [LICENSE](LICENSE).
