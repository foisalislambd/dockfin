# Service templates

Compose one-click templates shipped with Dockfin live in `compose/`.

- **Count:** 436 YAML files (Coolify-compatible catalog); 28 carry `# ignore: true` and are hidden from the catalog listing (408 listed), but stay resolvable so existing services keep working
- **Override path:** set `DOCKFIN_TEMPLATES_DIR` to load an alternate directory
- **Provenance:** adapted from Coolify’s public `templates/compose` catalog; see root `NOTICE`

Dockfin resolves magic env placeholders such as `SERVICE_URL_*` and `SERVICE_PASSWORD_*` when deploying a service from a template (Coolify-compatible).

Every template is validated by `TestTemplateCatalogValid`
(`internal/services/catalog_validate_test.go`): YAML parses, services have
an image or build, `# slogan:`/`# category:`/`# logo:` headers are present,
the logo file exists in `apps/web/public/svgs`, slugs are unique, there are
no `${VAR:?default}` interpolation mistakes or known-weak literal default
credentials, and `PrepareCompose` accepts the template. Use
`${VAR:-default}` for a default and a `SERVICE_PASSWORD_*` magic value
instead of a literal password.

Template images are pinned to version tags, not floating tags
(`latest`, `main`, `stable`, ...): a floating tag can silently pull a
new major version — or a compromised rebuild — on a fresh install.
`scripts/pin-template-images.py` resolves each floating reference to
the version tag pointing at the same digest (so pinning does not change
what installs today), rewrites the templates, and records anything it
cannot verify in `image-pin-allowlist.txt` with a reason. Run it again
to retry allowlisted images or, with `--update`, to move existing pins
forward; `--check` (no network) fails on unpinned images that are not
allowlisted. The catalog test enforces the same rule, so a new template
with a floating tag fails CI until it is pinned or allowlisted.
