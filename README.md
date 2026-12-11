# Turnstile

Adaptive overload-control proxy and virtual waiting room in Go.

> **Status:** Under active development (M0 scaffold).

## Overview

Turnstile sits in front of an HTTP application as an invisible pass-through while the backend is healthy. Under flash-crowd load, it limits concurrent in-flight requests at the proxy gate and activates a fair, Redis-backed virtual waiting room that admits users at the rate the backend can sustainably serve.

## Quickstart

```sh
task check
task build
```

See [docs/OPERATIONS.md](docs/OPERATIONS.md) for deployment and configuration details.

## Documentation

- [Architecture](docs/ARCHITECTURE.md)
- [Algorithms](docs/ALGORITHMS.md)
- [Experiments](docs/EXPERIMENTS.md)
- [Operations](docs/OPERATIONS.md)
- [Security](docs/SECURITY.md)

## License

[MIT](LICENSE)
