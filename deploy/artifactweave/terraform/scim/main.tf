# Two SCIM users and one SCIM group, managed through the SCIM API. The
# scenario qualifies the lifecycle of both resources (apply, plan, import and
# destroy), not sign-in. No password is set anywhere: the resources have none,
# and a user created through SCIM has none.
#
# Set update to change the resources as a second apply does. The provider
# replaces a user whose e-mail address changes (its emails argument forces a
# new resource), so the first user is deleted and created again.

resource "platform_scim_user" "first" {
  username = var.user_name
  active   = true
  emails = [{
    value   = var.update ? "${var.user_name}.updated@${var.email_domain}" : "${var.user_name}@${var.email_domain}"
    primary = true
  }]
}

resource "platform_scim_user" "second" {
  username = var.second_user_name
  active   = !var.update
  emails = [{
    value   = "${var.second_user_name}@${var.email_domain}"
    primary = true
  }]
}

# The members of the group: both users, and the first alone once update is
# set. A for expression keeps one list type either way, which a conditional
# between lists of different lengths does not.
locals {
  member_names = [
    for key, user in { first = platform_scim_user.first, second = platform_scim_user.second } :
    user.username if key == "first" || !var.update
  ]
}

# A SCIM group's id is its name, and the PUT the provider sends sets the
# members exactly.
resource "platform_scim_group" "this" {
  id           = var.group_name
  display_name = var.group_name
  members = [
    for name in local.member_names : {
      value   = name
      display = name
    }
  ]
}
