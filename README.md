# grafana-app-sdk

![Build Status](https://github.com/grafana/grafana-app-sdk/actions/workflows/main.yml/badge.svg) 
![Release Status](https://github.com/grafana/grafana-app-sdk/actions/workflows/release.yml/badge.svg)

> [!WARNING]  
> **This repository is currently *experimental*, which means that interfaces and behavior may change as it evolves.**
> Minor version increments may result in breaking changes, see [Migrations](docs/migrations/README.md) for details.

The `grafana-app-sdk` is an SDK for building apps on the Grafana App Platform. It includes a CLI that generates code and projects, plus libraries that make building apps easier.

## Documentation

**Start with the [Grafana App Platform developer guide](https://github.com/grafana/deployment_tools/blob/master/docs/grafana-app-platform/developer-guide/index.md).** It covers building, deploying, and operating apps on the App Platform, and it replaces the docs that used to live in this repository.

For Go API documentation, see [pkg.go.dev](https://pkg.go.dev/github.com/grafana/grafana-app-sdk#section-directories). Many packages also have a `README.md` with usage examples.

### Previous documentation

The docs that used to be in this repository are no longer maintained. They are kept at the [`v0.63.7` tag](https://github.com/grafana/grafana-app-sdk/tree/v0.63.7/docs) for reference, and may not match the current SDK:

- [Issue tracker tutorial](https://github.com/grafana/grafana-app-sdk/tree/v0.63.7/docs/tutorials/issue-tracker)
- [CLI reference](https://github.com/grafana/grafana-app-sdk/blob/v0.63.7/docs/cli.md)

Migration guides for breaking changes stay in this repository, in [docs/migrations](docs/migrations/README.md).

## Installing the CLI

```bash
go install github.com/grafana/grafana-app-sdk/cmd/grafana-app-sdk@latest
```

Make sure your `GOPATH/bin` (usually `$HOME/go/bin`) is in your `PATH`. You can also download a binary for your OS and architecture from the [latest release](https://github.com/grafana/grafana-app-sdk/releases/latest). Run `grafana-app-sdk version` to confirm the install.

## Contributing

See our [contributing guide](CONTRIBUTING.md) for instructions on how to contribute to the development of the SDK.
