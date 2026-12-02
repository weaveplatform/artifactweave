package settings

// Setting keys of the singleton settings table.
const (
	SettingUserLockPolicy           = "security.user_lock_policy"
	SettingPasswordExpirationPolicy = "security.password_expiration_policy"
	SettingPasswordPolicy           = "security.password_policy"
	// SettingBasicAuthEnabled is Access's
	// security.authentication.basic-authentication-enabled, the "Disable
	// Internal Password Login" switch: internal passwords only, never a
	// directory's.
	SettingBasicAuthEnabled = "security.basic_auth_enabled"
	// SettingPasswordEncryption holds the password encryption policy
	// (supported, required or unsupported).
	SettingPasswordEncryption = "security.password_encryption"

	// SettingHideUnauthorizedResources holds the descriptor's
	// security.hideUnauthorizedResources, which turns a download's 401 and
	// 403 into 404 on every repository (decision 0008, R4).
	SettingHideUnauthorizedResources = "security.hide_unauthorized_resources"

	SettingDefaultTokenExpiry = "token.default_expiry"
	SettingAnonymousAccess    = "security.anonymous_access"
	SettingTrashcan           = "trashcan"
	// SettingFolderDownload holds the shared types' FolderDownloadSettings
	// (folderDownloadConfig in the descriptor).
	SettingFolderDownload  = "folder_download"
	SettingBundleRetention = "distribution.bundle_retention"
	// SettingDistributionCallHome holds Distribution's call_home_enabled
	// (POST /distribution/api/v1/system/settings). It is stored and read
	// back but sends nothing: artifactweave has no usage endpoint to call.
	SettingDistributionCallHome = "distribution.call_home_enabled"
	// SettingSeeded marks that the built-in principals were created, so a
	// later start never recreates one an administrator removed.
	SettingSeeded = "bootstrap.seeded"
	// SettingBootstrapDescriptor marks that bootstrap.descriptor was
	// applied, so it is applied once.
	SettingBootstrapDescriptor = "bootstrap.descriptor_applied"
	// SettingAccessLockSettings holds the shared types' AccessLockSettings,
	// the Access user lock policy's fields that the lock and expiration
	// policies have no place for.
	SettingAccessLockSettings = "security.access_lock_settings"
	// SettingFederationPropagateCreatedTime holds whether a federated
	// repository's full sync gives each item its original creation time
	// (PUT federation/propagateCreatedTime), instance-wide as 7.x's is.
	SettingFederationPropagateCreatedTime = "federation.propagate_created_time"
	// SettingFederationPriority holds the federated repositories whose
	// outgoing events are dispatched first (PUT
	// federation/prioritization/{repoKey}), by key.
	SettingFederationPriority = "federation.priority"
	// SettingStorageQuotaWarning holds the global storage quota's armed-off
	// warning occurrences, so a restart neither forgets nor repeats them.
	SettingStorageQuotaWarning = "storage.quota_warning"
)
