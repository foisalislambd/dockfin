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
