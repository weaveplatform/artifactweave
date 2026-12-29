@goproxy
Feature: The go command verifies modules through a virtual Go repository
  A client whose only way out is one virtual repository keeps the go
  command's checksum verification: the virtual relays the checksum database
  (decision 0035). The database here is named sum.golang.org and signed with
  a key of its own, which GOSUMDB names.

  Background:
    Given the Go toolchain is available
    And a module proxy and a checksum database serve these modules:
      | module                    | version | recorded  |
      | example.com/acme/lib      | v1.0.0  | as served |
      | example.com/acme/tampered | v1.0.0  | otherwise |
    And the registry is running
    When I PUT "/artifactory/api/repositories/go-remote" as admin with body:
      """
      {"rclass":"remote","packageType":"go","url":"{upstream}"}
      """
    Then the response status is 200
    When I PUT "/artifactory/api/repositories/go-virtual" as admin with body:
      """
      {"rclass":"virtual","packageType":"go","repositories":["go-remote"]}
      """
    Then the response status is 200
    Given the registry is fronted by TLS
    And the Go proxy is "{tlsauthurl}/api/go/go-virtual"

  @go
  Scenario: A build is verified, also while the checksum database is down
    Given a file "first/go.mod" with content:
      """
      module example.com/app

      go 1.22

      require example.com/acme/lib v1.0.0
      """
    And a file "first/main.go" with content:
      """
      package main

      import lib "example.com/acme/lib"

      func main() { println(lib.Greeting) }
      """
    When I run go "build -mod=mod ." in "first"
    Then the command succeeds
    And the checksum database was asked
    And the file "first/go.sum" contains "example.com/acme/lib v1.0.0 h1:"
    When the checksum database stops
    And I run go "clean -modcache"
    Then the command succeeds
    # Without a go.sum the go command must look the module up again.
    Given a file "second/go.mod" with content:
      """
      module example.com/app

      go 1.22

      require example.com/acme/lib v1.0.0
      """
    And a file "second/main.go" with content:
      """
      package main

      import lib "example.com/acme/lib"

      func main() { println(lib.Greeting) }
      """
    When I run go "build -mod=mod ." in "second"
    Then the command succeeds
    And the file "second/go.sum" contains "example.com/acme/lib v1.0.0 h1:"
    And the server answered no request with 500 since the last command

  @go
  Scenario: A module that differs from its recorded hash is refused
    Given a file "app/go.mod" with content:
      """
      module example.com/app

      go 1.22

      require example.com/acme/tampered v1.0.0
      """
    And a file "app/main.go" with content:
      """
      package main

      import lib "example.com/acme/tampered"

      func main() { println(lib.Greeting) }
      """
    When I run go "build -mod=mod ." in "app"
    Then the command fails
    And the output contains "SECURITY ERROR"
