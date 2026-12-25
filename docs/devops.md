# Base OIApp DevOps delivery

The base `code-mode`, `file-store`, `filesystem`, `shell`, `skills` and `workspace` Apps have independent v1 deployment templates. The first five are ordinary single-package OIC units. Workspace is deliberately a `bundle:workspace` artifact containing Workspace, Filesystem, Shell and Skills; it is not flattened into a single App or an independent deployment of its delegated children.

## Reproducible build

On a Linux amd64 build host with Go and Rust installed:

```sh
python3 scripts/build-devops-input.py --app all
python3 deploy/release.py --app all
```

On another build host, supply a Linux amd64 Code Mode binary through `--code-mode-binary`. The input builder creates a new `dist/devops-input` tree and never edits App runtime directories. The release builder writes independent directories below `dist/devops`; existing release directories are refused rather than overwritten.

Regular packages contain only their manifest and runtime. The source manifests now carry explicit versions, while the packaged overlay adds a root `exports` declaration when the source manifest does not already publish one. The Workspace ZIP contains `bundle.yaml` and all four member packages, retaining the manager's existing `exports` declaration. ZIP entries are sorted, fixed to the ZIP epoch and normalized. The ZIP SHA-256 becomes `artifacts.app.version` and must match the site's approved release. `source/RELEASE.json` records entries, Service, Bundle members and Git provenance; official releases require `git_dirty: false`.

## Site boundary

The site owns OIC/OIS identity, tokens, trusted source paths, instance config, Service grants and loopback health checks. Single-App units use the normal OIC provider fields. Workspace uses `package: bundle:workspace`, the complete `bundle_packages` list and Bundle `inputs`; its direct instance is `workspace-manager`. Upgrades require `upgrade_instances` to approve every manager or delegated instance returned by the OIC dry-run. Unknown instances stop the upgrade before mutation. Undeploy retains member packages and workspace files.

Building and testing a release performs no production adoption, OIC trust update, instance restart or deployment. Those operations require a separately reviewed site revision and a DevOps version with explicit Bundle support.

Run `python3 -m unittest tests.test_devops` for package, probe and optional real SDK validation. Set `LOOM_DEVOPS_USE_DIR` to a compatible `loom-devops-use` checkout for SDK integration.
