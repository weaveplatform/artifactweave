// Package retention is release bundle v1 retention, Artifactory's
// /api/v1/bundle/retention service: its configuration and schedule, keep
// marks, the report of what a rule would delete, deletion, the audit and
// the scheduled run.
//
// # Role
//
// releases module, core layer.
//
// # Inputs
//
// Service reads and writes the retention singleton, keep marks and audit
// through the module's port.Store, and the retention schedule through
// platform/schedule in the same transaction. Deletions go through
// bundlev1.Service.Delete, the version delete path, so they have the same
// effects as DELETE .../release_bundle/{name}/{version} (decision 0010).
// With Items, a signed source version's folder in its storing repository
// goes in the same transaction (bundlev1.RemoveStored), as every version
// delete removes it.
// The scheduled run receives the schedule's Trigger, whose lease fence it
// calls last in each deletion's transaction.
//
// # Outputs
//
//   - Config, UpdateConfig (only the fields sent change; a negative count or
//     day value or a cron schedule.Parse refuses is kernel.ErrInvalid) and
//     SetEnabled. Each write reconfigures the schedule ScheduleRef, which
//     fires only while retention is enabled and automatic.
//   - Keep, Report, Delete and Audit, each ErrDisabled while retention is
//     disabled (405 on the wire, as JFrog answers).
//   - RuleQuery and RunQuery: the rules as port.CandidateQuery values.
//     MAX_VERSIONS_PER_RELEASE_BUNDLE keeps the newest N of each bundle name
//     and MAX_DAYS_TO_KEEP selects what is older than D days; zero turns a
//     rule off. The scheduled run deletes their union.
//   - ScheduledRun: at most max_deletions_per_background_run deletions as
//     SystemUser, oldest first, kept versions skipped, each in its own
//     transaction with a DELETE audit entry; the next run continues.
//
// # Invariants
//
//   - A version's time is its Created: for a received version, the receive
//     time. Versions stored as source and received as target are both
//     covered.
//   - While retention is enabled no deletion here, and no direct version
//     delete (bundlev1.ErrKept), removes a kept version; while it is
//     disabled keep marks are not enforced and the run does nothing.
//   - An audit entry is written in the transaction of the change it
//     records.
//
// # References
//
//   - Decision 0023:
//     docs/research/decisions/0023-release-bundles-and-distribution.md,
//     "Artifactory side".
//   - Decision 0033: docs/research/decisions/0033-persistent-work-queue.md.
//   - Decision 0043: docs/research/decisions/0043-api-reliability.md (the
//     operations' paging and idempotency).
//   - Research 16: docs/research/16-enterprise-products.md, section 1.
//   - https://github.com/weaveplatform/artifactweave/issues/2092
//
// # Status
//
// P15: RET-01 serves retention v1. Its deletes never archive: RET-02 refuses
// the Distribution deletes' archive flag (DV-213).
//
// # Testing
//
// service_test.go drives the service over the in-memory store: the rules
// over synthetic histories, configuration merge and validation, keep marks,
// the 405 refusals, deletion and the scheduled run's cap and continuation
// with an injected clock, through the schedule's work item.
// P18 counts committed source version deletions through the shared
// bundle service, including those requested by retention.
package retention
