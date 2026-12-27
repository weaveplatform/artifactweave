output "first_user_name" {
  value       = platform_scim_user.first.username
  description = "User name of the first SCIM user, which is its import ID."
}

output "second_user_name" {
  value       = platform_scim_user.second.username
  description = "User name of the second SCIM user, which is its import ID."
}

output "group_id" {
  value       = platform_scim_group.this.id
  description = "ID of the SCIM group, which is its name and its import ID."
}
