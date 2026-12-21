# Migrations

As the grafana-app-sdk is still both pre-1.0 and _experimental_, breaking changes may be introduced on minor version upgrades. 
This directory contains notes on the breaking changes (which are also typically in release notes on the first patch version 
of the minor version bump, for example, see [the v0.15.0 release notes](https://github.com/grafana/grafana-app-sdk/releases/tag/v0.15.0)), 
and instructions on what to do to migrate your project to the new version. Scripts may be included for more complex upgrades, if and when they occur. 

Minor version upgrades without a migration doc have no breaking changes or changes which are wholly handled by the `grafana-app-sdk generate` command.

## Index

* [Plugin manifests and incremental v3 migration](plugin-manifest.md)

* [v0.14.x → v0.15.x](v0.15.md)
* [v0.25+ → v0.27.x](v0.27.md)
* [v0.27.x → v0.28.x](v0.28.md)
* [v0.28+ → v0.30.x](v0.30.md)
* [v0.30+ → v0.32.x](v0.32.md)
* [v0.39+ → v0.40.x](v0.40.md)
* [v0.51+ → v0.52.x](v0.52.md)
* [v0.60.x → v0.61.x](v0.61.md)
* [v0.61.x → v0.62.x](v0.62.md)
* [v0.64.x → v0.65.x](v0.65.md)
* [v0.65.x → v0.66.x](v0.66.md)
* [v0.66.x → v0.67.x](v0.67.md)
* [v0.67.x → v0.68.x](v0.68.md)
