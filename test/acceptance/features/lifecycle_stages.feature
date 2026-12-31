Feature: Lifecycle stages
  A stage and an environment are one record: the stage operations add a
  category and times to the environments repositories are assigned to
  (Access API, issue #2836).

  Background:
    Given the registry is running

  Scenario: The built-in stages
    When I GET "/access/api/v2/stages/PROD" as admin
    Then the response status is 200
    And the JSON field "category" equals "release"
    When I DELETE "/access/api/v2/stages/DEV" as admin
    Then the response status is 400
    And the response body contains "is built in and can not be modified"

  Scenario: A stage is an environment
    When I POST "/access/api/v2/stages" as admin with body:
      """
      {"name": "STAGE-QA"}
      """
    Then the response status is 201
    And the JSON field "scope" equals "global"
    And the JSON field "category" equals "promote"
    When I GET "/access/api/v1/environments" as admin
    Then the response status is 200
    And the response body contains "STAGE-QA"
    When I PATCH "/access/api/v2/stages/STAGE-QA" as admin with body:
      """
      {"category": "none"}
      """
    Then the response status is 200
    And the JSON field "category" equals "none"
    When I POST "/access/api/v2/stages/STAGE-QA/rename" as admin with body:
      """
      {"new_name": "STAGE-UAT"}
      """
    Then the response status is 200
    And the JSON field "name" equals "STAGE-UAT"
    When I GET "/access/api/v2/stages/STAGE-QA" as admin
    Then the response status is 404
    When I DELETE "/access/api/v2/stages/STAGE-UAT" as admin
    Then the response status is 204

  Scenario: An environment is a stage
    When I POST "/access/api/v1/environments" as admin with body:
      """
      {"name": "ENV-STAGE"}
      """
    Then the response status is 201
    When I GET "/access/api/v2/stages/ENV-STAGE" as admin
    Then the response status is 200
    And the JSON field "category" equals "promote"
    When I DELETE "/access/api/v1/environments/ENV-STAGE" as admin
    Then the response status is 204

  Scenario: A project's stage
    When I POST "/access/api/v1/projects" as admin with body:
      """
      {"project_key": "stagep", "display_name": "Stage project"}
      """
    Then the response status is 201
    When I POST "/access/api/v2/stages" as admin with body:
      """
      {"name": "stagep-QA", "project_key": "stagep"}
      """
    Then the response status is 201
    And the JSON field "scope" equals "project"
    When I GET "/access/api/v2/stages?project_key=stagep&scope=project" as admin
    Then the response status is 200
    And the response body contains "stagep-QA"
    When I GET "/access/api/v2/stages/stagep-QA" as admin
    Then the response status is 404
    When I DELETE "/access/api/v2/stages/stagep-QA?project_key=stagep" as admin
    Then the response status is 204
