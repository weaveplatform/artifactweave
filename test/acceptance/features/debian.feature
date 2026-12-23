@debian @client_images
Feature: Debian repositories deliver signed apt metadata and real packages
  A fresh apt client verifies the InRelease signature and package checksums
  before it installs a dpkg-built package from a local or federated repository.

  Scenario Outline: apt installs a signed package from a <class> repository
    Given the registry is running
    And the Debian client can reach the registry
    When I create a Debian signing pair "deb-sign"
    Then the response status is 201
    When I PUT "/artifactory/api/repositories/<repo>" as admin with body:
      """
      {"rclass":"<class>","packageType":"debian","primaryKeyPairRef":"deb-sign"}
      """
    Then the response status is 200
    Given a dpkg-built Debian package "alpha" at "1.0" under "debian"
    When I deploy the file "debian/alpha_1.0_amd64.deb" to "/artifactory/<repo>/pool/main/a/alpha/alpha_1.0_amd64.deb;deb.distribution=stable;deb.component=main;deb.architecture=amd64" as admin
    Then the response status is 201
    When I GET "/artifactory/<repo>/dists/stable/InRelease" as admin until the response status is 200
    Then the response status is 200
    Given the apt repository is "<repo>"
    When I run apt "update"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run apt "install -y alpha"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the response body contains "Setting up alpha"

    Examples:
      | class     | repo      |
      | local     | deb-local |
      | federated | deb-fed   |

  # ddebSupported is JFrog's "Enable indexing with debug symbols (.ddeb)":
  # without it a .ddeb is stored but left out of Packages (#1373), where it
  # once answered 400 "Debian debug packages are disabled".
  Scenario Outline: a <class> repository stores a .ddeb and indexes it only with ddebSupported <setting>
    Given the registry is running
    And the Debian client can reach the registry
    When I PUT "/artifactory/api/repositories/<repo>" as admin with body:
      """
      {"rclass":"<class>","packageType":"debian","ddebSupported":<setting>}
      """
    Then the response status is 200
    # The .ddeb is its own package (beta here), not a renamed copy of the
    # .deb, which an index lists once. It goes first, so an index that lists
    # the later .deb was rebuilt after the .ddeb was stored.
    Given a dpkg-built Debian package "beta" at "1.0" under "debian"
    And a dpkg-built Debian package "alpha" at "1.0" under "debian"
    When I deploy the file "debian/beta_1.0_amd64.deb" to "/artifactory/<repo>/pool/main/b/beta/beta_1.0_amd64.ddeb;deb.distribution=stable;deb.component=main;deb.architecture=amd64" as admin
    Then the response status is 201
    When I GET "/artifactory/<repo>/pool/main/b/beta/beta_1.0_amd64.ddeb" as admin
    Then the response status is 200
    When I deploy the file "debian/alpha_1.0_amd64.deb" to "/artifactory/<repo>/pool/main/a/alpha/alpha_1.0_amd64.deb;deb.distribution=stable;deb.component=main;deb.architecture=amd64" as admin
    Then the response status is 201
    When I GET "/artifactory/<repo>/dists/stable/main/binary-amd64/Packages" as admin until the response body contains "Filename: pool/main/a/alpha/alpha_1.0_amd64.deb"
    Then the response body <listed> "Filename: pool/main/b/beta/beta_1.0_amd64.ddeb"

    Examples:
      | class     | repo          | setting | listed           |
      | local     | deb-ddeb-off  | false   | does not contain |
      | local     | deb-ddeb-on   | true    | contains         |
      | federated | deb-fddeb-off | false   | does not contain |

  # The client image keeps apt's indexes compressed and asks for gzip first;
  # setting the Order value itself (not a list entry) replaces that list, so
  # apt asks for <form> by name first and would fall back to <next> only if
  # that failed. Install then reads the index apt kept in the <form> form.
  @debian_index_forms
  Scenario Outline: apt reads the <form> index a repository's optionalIndexCompressionFormats adds
    Given the registry is running
    And the Debian client can reach the registry
    When I create a Debian signing pair "deb-sign"
    Then the response status is 201
    When I PUT "/artifactory/api/repositories/deb-forms" as admin with body:
      """
      {"rclass":"local","packageType":"debian","primaryKeyPairRef":"deb-sign","optionalIndexCompressionFormats":["bz2","lzma","xz"]}
      """
    Then the response status is 200
    Given a dpkg-built Debian package "alpha" at "1.0" under "debian"
    When I deploy the file "debian/alpha_1.0_amd64.deb" to "/artifactory/deb-forms/pool/main/a/alpha/alpha_1.0_amd64.deb;deb.distribution=stable;deb.component=main;deb.architecture=amd64" as admin
    Then the response status is 201
    When I GET "/artifactory/deb-forms/dists/stable/InRelease" as admin until the response status is 200
    Then the response status is 200
    Given the apt repository is "deb-forms"
    When I run apt "-o Acquire::CompressionTypes::Order=<form> -o Acquire::By-Hash=no -o Debug::Acquire::http=true update"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the response body contains "/dists/stable/main/binary-amd64/Packages.<form> HTTP/1.1"
    And the response body does not contain "/binary-amd64/Packages.<next> HTTP/1.1"
    And the response body does not contain "/binary-amd64/Packages.gz HTTP/1.1"
    When I run apt "install -y alpha"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the response body contains "Setting up alpha"

    Examples:
      | form | next |
      | bz2  | xz   |
      | lzma | xz   |
      | xz   | bz2  |

  # jf reads the repository's primaryKeyPairRef and downloads that pair's
  # public half by name as the APT keyring it names in signed-by (#2514).
  @jf @debian_import_key
  Scenario: jf setup apt --import-key installs the repository's signing key
    Given the registry is running
    And the Debian client can reach the registry
    When I create a Debian signing pair "deb-sign"
    Then the response status is 201
    When I PUT "/artifactory/api/repositories/deb-keyed" as admin with body:
      """
      {"rclass":"local","packageType":"debian","primaryKeyPairRef":"deb-sign"}
      """
    Then the response status is 200
    Given a dpkg-built Debian package "alpha" at "1.0" under "debian"
    When I deploy the file "debian/alpha_1.0_amd64.deb" to "/artifactory/deb-keyed/pool/main/a/alpha/alpha_1.0_amd64.deb;deb.distribution=stable;deb.component=main;deb.architecture=amd64" as admin
    Then the response status is 201
    When I GET "/artifactory/deb-keyed/dists/stable/InRelease" as admin until the response status is 200
    Then the response status is 200
    When I run jf setup apt "--repo=deb-keyed --dist=stable --component=main --import-key" and then apt-get "install -y alpha"
    Then the command succeeds
    And the server answered 200 to GET "/artifactory/api/security/keypair/deb-sign/public" since the last command
    And the server answered no request with 500 since the last command
    And the response body contains "Setting up alpha"

  @debian_remote
  Scenario: apt installs through a remote cache and reuses it offline
    Given the registry is running
    And the Debian client can reach the registry
    When I create a Debian signing pair "deb-sign"
    Then the response status is 201
    Given a Debian upstream serves "alpha" at "1.0"
    And the Debian upstream redirects "alpha" at "1.0"
    When I PUT "/artifactory/api/repositories/deb-remote" as admin with body:
      """
      {"rclass":"remote","packageType":"debian","url":"{upstream}"}
      """
    Then the response status is 200
    When I GET "/artifactory/deb-remote/dists/stable/InRelease" as admin
    And the generic upstream received 1 GET requests for "/dists/stable/InRelease"
    Then the response status is 200
    Given the apt repository is "deb-remote"
    When I run apt "update"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run apt "install -y alpha"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the response body contains "Setting up alpha"
    When I GET "/artifactory/deb-remote-cache/pool/main/a/alpha/alpha_1.0_amd64.deb" as admin
    Then the response status is 200
    Given the generic upstream stops
    When I clear the apt client cache
    And I run apt "update"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run apt "install -y alpha"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the response body contains "Setting up alpha"

  Scenario: a remote caches an invalid index as fetched but never invalid package bytes
    Given the registry is running
    When I create a Debian signing pair "deb-sign"
    Then the response status is 201
    Given a Debian upstream serves "alpha" at "1.0"
    When I PUT "/artifactory/api/repositories/deb-bad-remote" as admin with body:
      """
      {"rclass":"remote","packageType":"debian","url":"{upstream}"}
      """
    Then the response status is 200
    Given the Debian upstream publishes an invalid Packages index
    When I GET "/artifactory/deb-bad-remote/dists/stable/main/binary-amd64/Packages.gz" as admin
    Then the response status is 200
    And the response body contains "invalid Packages index"
    When I GET "/artifactory/deb-bad-remote-cache/dists/stable/main/binary-amd64/Packages.gz" as admin
    Then the response status is 200
    And the response body contains "invalid Packages index"
    Given the Debian upstream corrupts "alpha" at "1.0"
    When I GET "/artifactory/deb-bad-remote/pool/main/a/alpha/alpha_1.0_amd64.deb" as admin
    Then the response status is 502
    When I GET "/artifactory/deb-bad-remote-cache/pool/main/a/alpha/alpha_1.0_amd64.deb" as admin
    Then the response status is 404

  @debian_virtual
  Scenario: apt installs from both ordered members of a signed virtual repository
    Given the registry is running
    And the Debian client can reach the registry
    When I create a Debian signing pair "deb-sign"
    Then the response status is 201
    When I PUT "/artifactory/api/repositories/deb-first" as admin with body:
      """
      {"rclass":"local","packageType":"debian","primaryKeyPairRef":"deb-sign"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/deb-second" as admin with body:
      """
      {"rclass":"local","packageType":"debian","primaryKeyPairRef":"deb-sign"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/deb-virtual" as admin with body:
      """
      {"rclass":"virtual","packageType":"debian","repositories":["deb-first","deb-second"],"keyPair":"deb-sign"}
      """
    Then the response status is 200
    Given a dpkg-built Debian package "alpha" at "1.0" under "first"
    When I deploy the file "first/alpha_1.0_amd64.deb" to "/artifactory/deb-first/pool/main/a/alpha/alpha_1.0_amd64.deb;deb.distribution=stable;deb.component=main;deb.architecture=amd64" as admin
    Then the response status is 201
    When I GET "/artifactory/deb-first/dists/stable/InRelease" as admin until the response status is 200
    Then the response status is 200
    Given a dpkg-built Debian package "beta" at "1.0" under "second"
    When I deploy the file "second/beta_1.0_amd64.deb" to "/artifactory/deb-second/pool/main/b/beta/beta_1.0_amd64.deb;deb.distribution=stable;deb.component=main;deb.architecture=amd64" as admin
    Then the response status is 201
    When I GET "/artifactory/deb-second/dists/stable/InRelease" as admin until the response status is 200
    Then the response status is 200
    Given a dpkg-built Debian package "alpha" at "1.0" variant "1" under "second"
    When I deploy the file "second/alpha_1.0_amd64.deb" to "/artifactory/deb-second/pool/main/a/alpha/alpha_1.0_amd64.deb;deb.distribution=stable;deb.component=main;deb.architecture=amd64" as admin
    Then the response status is 201
    When I GET "/artifactory/deb-second/dists/stable/InRelease" as admin until the response status is 200
    Then the response status is 200
    When I GET "/artifactory/deb-virtual/dists/stable/InRelease" as admin
    Then the response status is 200
    When I GET "/artifactory/deb-virtual/pool/main/a/alpha/alpha_1.0_amd64.deb" as admin
    Then the response status is 200
    And the Debian response body matches the file "first/alpha_1.0_amd64.deb"
    Given the apt repository is "deb-virtual"
    When I run apt "update"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run apt "install -y alpha beta"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the response body contains "Setting up alpha"
    And the response body contains "Setting up beta"
    When I POST "/artifactory/api/repositories/deb-virtual" as admin with body:
      """
      {"repositories":["deb-second","deb-first"]}
      """
    Then the response status is 200
    When I GET "/artifactory/deb-virtual/pool/main/a/alpha/alpha_1.0_amd64.deb" as admin
    Then the response status is 200
    And the Debian response body matches the file "second/alpha_1.0_amd64.deb"

  @debian_virtual_remote
  Scenario: apt installs a remote member through a signed virtual repository offline
    Given the registry is running
    And the Debian client can reach the registry
    When I create a Debian signing pair "deb-sign"
    Then the response status is 201
    Given a Debian upstream serves "alpha" at "1.0"
    When I PUT "/artifactory/api/repositories/deb-member-remote" as admin with body:
      """
      {"rclass":"remote","packageType":"debian","url":"{upstream}"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/deb-remote-virtual" as admin with body:
      """
      {"rclass":"virtual","packageType":"debian","repositories":["deb-member-remote"],"keyPair":"deb-sign"}
      """
    Then the response status is 200
    When I GET "/artifactory/deb-remote-virtual/dists/stable/InRelease" as admin
    Then the response status is 200
    Given the apt repository is "deb-remote-virtual"
    When I run apt "update"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run apt "install -y alpha"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the response body contains "Setting up alpha"
    Given the generic upstream stops
    When I clear the apt client cache
    And I run apt "update"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run apt "install -y alpha"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the response body contains "Setting up alpha"

  Scenario: apt downloads a complete verified Debian source package
    Given the registry is running
    And the Debian client can reach the registry
    When I create a Debian signing pair "deb-sign"
    Then the response status is 201
    When I PUT "/artifactory/api/repositories/deb-source" as admin with body:
      """
      {"rclass":"local","packageType":"debian","primaryKeyPairRef":"deb-sign"}
      """
    Then the response status is 200
    Given a dpkg-built Debian source package under "source"
    When I deploy the file "source/alpha_1.0-1.dsc" to "/artifactory/deb-source/pool/main/a/alpha/alpha_1.0-1.dsc;dsc.distribution=stable;dsc.component=main" as admin
    Then the response status is 201
    When I GET "/artifactory/deb-source/dists/stable/main/source/Sources" as admin
    Then the response status is 404
    When I deploy the file "source/alpha_1.0.orig.tar.gz" to "/artifactory/deb-source/pool/main/a/alpha/alpha_1.0.orig.tar.gz" as admin
    Then the response status is 201
    When I deploy the file "source/alpha_1.0-1.debian.tar.xz" to "/artifactory/deb-source/pool/main/a/alpha/alpha_1.0-1.debian.tar.xz" as admin
    Then the response status is 201
    When I GET "/artifactory/deb-source/dists/stable/main/source/Sources" as admin until the response status is 200
    Then the response status is 200
    When I POST "/artifactory/api/deb/reindex/deb-source?writeProps=0" as admin
    Then the response status is 200
    And the response body is "Recalculating index for Debian repository deb-source scheduled to run."
    When I GET "/artifactory/deb-source/dists/stable/main/source/Sources" as admin
    Then the response status is 200
    Given the apt source repository is "deb-source"
    When I run apt "update"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run apt "source --download-only alpha"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the file "alpha_1.0-1.dsc" exists
    And the file "alpha_1.0.orig.tar.gz" exists
    And the file "alpha_1.0-1.debian.tar.xz" exists

  @debian_remote_source
  Scenario: apt downloads a source package through a remote cache and reuses it offline
    Given the registry is running
    And the Debian client can reach the registry
    When I create a Debian signing pair "deb-sign"
    Then the response status is 201
    Given a Debian upstream serves the complete source package
    When I PUT "/artifactory/api/repositories/deb-source-remote" as admin with body:
      """
      {"rclass":"remote","packageType":"debian","url":"{upstream}"}
      """
    Then the response status is 200
    Given the apt source repository is "deb-source-remote"
    When I run apt "update"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run apt "source --download-only alpha"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the file "alpha_1.0-1.dsc" exists
    And the file "alpha_1.0.orig.tar.gz" exists
    And the file "alpha_1.0-1.debian.tar.xz" exists
    Given the generic upstream stops
    When I clear the apt client cache
    And I run apt "update"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run apt "source --download-only alpha"
    Then the command succeeds
    And the server answered no request with 500 since the last command

  @debian_permissions
  Scenario: index-only permission cannot disclose or deploy a Debian package
    Given the registry is running
    When I create a Debian signing pair "deb-sign"
    Then the response status is 201
    When I PUT "/artifactory/api/repositories/deb-safety" as admin with body:
      """
      {"rclass":"local","packageType":"debian","primaryKeyPairRef":"deb-sign"}
      """
    Then the response status is 200
    Given a dpkg-built Debian package "alpha" at "1.0" under "safety"
    When I deploy the file "safety/alpha_1.0_amd64.deb" to "/artifactory/deb-safety/pool/main/a/alpha/alpha_1.0_amd64.deb;deb.distribution=stable;deb.component=main;deb.architecture=amd64" as admin
    Then the response status is 201
    When I GET "/artifactory/deb-safety/dists/stable/main/binary-amd64/Packages.gz" as admin until the response status is 200
    Then the response status is 200
    When I PUT "/artifactory/api/security/users/deb-index-only" as admin with body:
      """
      {"name":"deb-index-only","email":"deb-index-only@example.com","password":"Index-pass1"}
      """
    Then the response status is 201
    When I PATCH "/access/api/v2/users/deb-index-only/groups" as admin with JSON:
      """
      {"remove":["readers"]}
      """
    Then the response status is 200
    When I POST "/access/api/v2/permissions" as admin with body:
      """
      {"name":"debian-index-only","resources":{"artifact":{"actions":{"users":{"deb-index-only":["READ"]}},"targets":{"deb-safety":{"include_patterns":["dists/stable/main/binary-amd64/Packages.gz","dists/stable/main/binary-amd64/by-hash/SHA256/*"]}}}}}
      """
    Then the response status is 201
    When I GET "/artifactory/deb-safety/pool/main/a/alpha/alpha_1.0_amd64.deb" as "deb-index-only" with password "Index-pass1"
    Then the response status is 403
    When I GET "/artifactory/deb-safety/dists/stable/main/binary-amd64/Packages.gz" as "deb-index-only" with password "Index-pass1"
    Then the response status is 403
    When I GET the Debian by-hash index for "deb-safety" as "deb-index-only" with password "Index-pass1"
    Then the response status is 403
    When I deploy the Debian file "safety/alpha_1.0_amd64.deb" to "/artifactory/deb-safety/pool/main/a/alpha/alpha_1.0_amd64.deb;deb.distribution=stable;deb.component=main;deb.architecture=amd64" as "deb-index-only" with password "Index-pass1"
    Then the response status is 403

  @debian_lifecycle
  Scenario: delete and restore rebuild the signed Debian index
    Given the registry is running
    And the Debian client can reach the registry
    When I create a Debian signing pair "deb-sign"
    Then the response status is 201
    When I PUT "/artifactory/api/repositories/deb-lifecycle" as admin with body:
      """
      {"rclass":"local","packageType":"debian","primaryKeyPairRef":"deb-sign"}
      """
    Then the response status is 200
    Given a dpkg-built Debian package "alpha" at "1.0" under "lifecycle"
    When I deploy the file "lifecycle/alpha_1.0_amd64.deb" to "/artifactory/deb-lifecycle/pool/main/a/alpha/alpha_1.0_amd64.deb;deb.distribution=stable;deb.component=main;deb.architecture=amd64" as admin
    Then the response status is 201
    When I GET "/artifactory/deb-lifecycle/dists/stable/main/binary-amd64/Packages.gz" as admin until the response status is 200
    Then the response status is 200
    When I POST "/artifactory/api/deb/reindex/deb-lifecycle" as admin
    Then the response status is 200
    Given the apt repository is "deb-lifecycle"
    When I run apt "update"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run apt "install -y alpha"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I DELETE "/artifactory/deb-lifecycle/pool/main/a/alpha/alpha_1.0_amd64.deb" as admin
    Then the response status is 204
    When I GET "/artifactory/deb-lifecycle/dists/stable/main/binary-amd64/Packages.gz" as admin until the response status is 404
    Then the response status is 404
    When I POST "/artifactory/api/trash/restore/deb-lifecycle/pool/main/a/alpha/alpha_1.0_amd64.deb?to=deb-lifecycle" as admin with body:
      """
      {}
      """
    Then the response status is 202
    When I GET "/artifactory/deb-lifecycle/dists/stable/main/binary-amd64/Packages.gz" as admin until the response status is 200
    Then the response status is 200
    When I clear the apt client cache
    And I run apt "update"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run apt "install -y alpha"
    Then the command succeeds
    And the server answered no request with 500 since the last command

  @debian_snapshot
  Scenario: apt installs through an immutable Debian snapshot metadata root
    Given the registry is running
    And the Debian client can reach the registry
    When I create a Debian signing pair "deb-sign"
    Then the response status is 201
    When I PUT "/artifactory/api/repositories/deb-snapshot-source" as admin with body:
      """
      {"rclass":"local","packageType":"debian","primaryKeyPairRef":"deb-sign"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/deb-snapshot-target" as admin with body:
      """
      {"rclass":"local","packageType":"debian"}
      """
    Then the response status is 200
    Given a dpkg-built Debian package "alpha" at "1.0" under "snapshot"
    When I deploy the file "snapshot/alpha_1.0_amd64.deb" to "/artifactory/deb-snapshot-source/pool/main/a/alpha/alpha_1.0_amd64.deb;deb.distribution=stable;deb.component=main;deb.architecture=amd64" as admin
    Then the response status is 201
    When I GET "/artifactory/deb-snapshot-source/dists/stable/InRelease" as admin until the response status is 200
    Then the response status is 200
    When I POST "/artifactory/api/deb/deb-snapshot-source/snapshot" as admin with body:
      """
      {"tag":"first","targetRepo":"deb-snapshot-target","distribution":"stable"}
      """
    Then the response status is 200
    When I GET "/artifactory/api/deb/deb-snapshot-target/snapshots/first/dists/stable/InRelease" as admin
    Then the response status is 200
    Given the apt snapshot repository is "deb-snapshot-target" at tag "first"
    When I run apt "update"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run apt "install -y alpha"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the response body contains "Setting up alpha"
    When I POST "/artifactory/api/deb/deb-snapshot-source/snapshot" as admin with body:
      """
      {"tag":"first","targetRepo":"deb-snapshot-target","distribution":"stable"}
      """
    Then the response status is 409
    When I POST "/artifactory/api/deb/deb-snapshot-source/snapshot?async=1" as admin with body:
      """
      {"tag":"second","targetRepo":"deb-snapshot-target","distribution":"stable"}
      """
    Then the response status is 200
    When I GET "/artifactory/api/deb/deb-snapshot-target/snapshots/second/dists/stable/InRelease" as admin until the response status is 200
    Then the response status is 200
    When I PUT "/artifactory/deb-snapshot-target/snapshots/first/dists/stable/Release" as admin with body:
      """
      corrupted snapshot metadata
      """
    Then the response status is 409
    When I DELETE "/artifactory/deb-snapshot-target/snapshots/first/dists/stable/Release" as admin
    Then the response status is 409
    When I DELETE "/artifactory/deb-snapshot-target/snapshots/first" as admin
    Then the response status is 204
    When I GET "/artifactory/api/deb/deb-snapshot-target/snapshots/first/dists/stable/InRelease" as admin
    Then the response status is 404

  @debian_snapshot_remote_virtual
  Scenario: apt uses metadata snapshots of a remote member and virtual repository
    Given the registry is running
    And the Debian client can reach the registry
    When I create a Debian signing pair "deb-sign"
    Then the response status is 201
    Given a Debian upstream serves "alpha" at "1.0"
    When I PUT "/artifactory/api/repositories/deb-snapshot-remote" as admin with body:
      """
      {"rclass":"remote","packageType":"debian","url":"{upstream}"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/deb-snapshot-virtual" as admin with body:
      """
      {"rclass":"virtual","packageType":"debian","repositories":["deb-snapshot-remote"],"keyPair":"deb-sign"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/deb-snapshot-store" as admin with body:
      """
      {"rclass":"local","packageType":"debian"}
      """
    Then the response status is 200
    When I POST "/artifactory/api/deb/deb-snapshot-virtual/snapshot" as admin with body:
      """
      {"tag":"virtual","targetRepo":"deb-snapshot-store","distribution":"stable"}
      """
    Then the response status is 200
    Given the apt snapshot repository is "deb-snapshot-store" at tag "virtual"
    When I run apt "update"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run apt "install -y alpha"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    And the response body contains "Setting up alpha"
    When I GET "/artifactory/deb-snapshot-remote-cache/pool/main/a/alpha/alpha_1.0_amd64.deb" as admin
    Then the response status is 200
    When I POST "/artifactory/api/deb/deb-snapshot-remote/snapshot" as admin with body:
      """
      {"tag":"remote","targetRepo":"deb-snapshot-store","distribution":"stable"}
      """
    Then the response status is 200
    Given the generic upstream stops
    When I clear the apt client cache
    Given the apt snapshot repository is "deb-snapshot-store" at tag "remote"
    When I run apt "update"
    Then the command succeeds
    And the server answered no request with 500 since the last command
    When I run apt "install -y alpha"
    Then the command succeeds
    And the server answered no request with 500 since the last command
