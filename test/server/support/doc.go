// Package support holds server-route test data and request helpers shared by
// independently runnable protocol test packages. Production code must not
// import this package.
//
// # Role
//
// Test support, outside the modules, for the server-assembly suites under
// test/server and for the router's guards in internal/app.
//
// # Inputs
//
//   - The stores, authentication and format packages the fixtures are built
//     from.
//
// # Outputs
//
//   - The route inventory of each format (DockerRoutes, GoRoutes, HelmRoutes,
//     MavenRoutes, NPMRoutes, NuGetRoutes, PyPIRoutes, TerraformRoutes,
//     TerraformBackendRoutes). Each format's suite holds its status and
//     principal tables to its inventory, and the router's guards in
//     internal/app count those routes as covered; DockerHandwrittenRoutes and
//     NPMGeneratedRoutes give those guards the parts they treat apart.
//   - CheckEnvelope, which holds an error answer to its apierror profile's
//     document, for the status tables of internal/app and the format suites.
//   - Request helpers (Do, Basic, Bearer, ArtifactoryError) and seeding (Seed,
//     over any SeedStore, with the fast TestHash and CheapHash, the hash of
//     the shared password).
//   - The artifacts module's Repositories and Layouts, bound as the server
//     binds them, for the tests of other modules that apply through them,
//     with the artifacts record and store port those tests seed or wrap
//     (Item, RepoFilter and RepoStore).
//   - RunAccessArtifactsSQL and AccessArtifactsSQLStore: real SQLite and
//     PostgreSQL composition for compound access/artifact transaction tests,
//     with a fresh database or scratch schema for each factory call.
//   - Format fixtures: npm publish bodies and tarballs, NuGet packages and
//     PDBs, Helm charts, OCI images and manifests, Terraform repositories and
//     the backend keyring, and the gzip-compressed tar archives of Conan and
//     CRAN (TarGz).
//
// # References
//
//   - Decision 0015: docs/research/decisions/0015-testing-and-acceptance.md.
//   - docs/testing/server-test-ownership.md: how CI selection gives the
//     package an owner.
//   - https://github.com/weaveplatform/artifactweave/issues/673
//
// # Status
//
// API-01 (#2394) adds CheckEnvelope.
//
// RUN-02 adds UnreadBody for checking routes that ignore request bodies.
//
// Implemented P9b (issue 673). P11 adds the isolated access/artifact SQL factory
// for compound project lifecycle and environment-reference tests.
package support
