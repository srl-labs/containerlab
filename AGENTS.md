# Agents

## Git workflow

- Never force-push. Commits always go on top of the remote branch history with `git push`.
- Amending, rebasing, or rewriting already-pushed commits is a force push and requires the user's explicit request. Without it, add a follow-up commit instead.
- `--force-with-lease` (and any other flag that rewrites remote history) counts as a force push and is subject to the same rule.

This rule applies to every agent working in this repository, in every session, unless the user explicitly asks for a force push for a specific push.

Containerlab is a CLI tool for building and managing labs with containerized network devices. It provides a simple and efficient way to create both small and large network topologies using Docker containers.

## Repository structure

The repository is organized as follows:

- `.github/workflows`: Contains GitHub Actions workflows for CI/CD.
- `bin`: Directory where the built containerlab binary is placed.
- `cmd`: Contains the main command-line interface code for containerlab written with Cobra framework.
- `core`: Contains the core logic of containerlab, including lab management, topology parsing, and other functionalities.
- `docs`: Contains the documentation for containerlab, built with the Zensical static site generator.
- `nodes`: Contains the definitions and implementations of different types of network nodes that can be used in labs.
- `links`: Contains the logic for managing links between nodes in the lab.
- `tests`: Contains unit and integration tests for containerlab.
- `runtime`: Contains the runtime (docker and podman) logic for managing the lifecycle of labs and nodes.

## Documentation

Documentation is built with the Zensical static site generator (the successor to mkdocs-material, by the same team) and is present in the `docs` directory. Zensical is installed via the `docs` uv dependency group and still reads the existing `mkdocs.yml` configuration. To serve the documentation locally, use:

```bash
make serve-docs
```

To cleanup all started labs, use:

```bash
clab des -a -c -y
```

## Formatting

To format the code, use:

```bash
make format
```
Always run before pushing code.

## Building

The build and test automation is done in Makefile.

To build the clab binary, use:

```bash
make build
```

When building, the containerlab binary (alias `clab`) is placed in the `bin` directory.

## Testing

The unit tests are implemented with Go's built-in testing framework. To run the tests, use the following command:

```bash
make test
```

The integration tests are implemented with Robot Framework. To run the tests, use the following command:

```bash
CLAB_BIN=$(pwd)/bin/containerlab ./tests/rf-run.sh docker tests/<path to robot file>
```

When integration tests are run, the lab is destroyed automatically after the test ends.

To run lab deployment with debug logs, use `-d` flag.
