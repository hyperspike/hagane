# Authorization for the shop API.
package authz

import rego.v1
import data.lib.roles
import data.lib.roles as r2

# METADATA
# title: Allow a request
# description: |
#   Allows admins and owners.
default allow := false

allow if {
	roles.is_admin(input.user)
}

allow if {
	some owner in owners
	owner == input.user
	r2.known[input.user]
}

# Owners of the resource.
owners contains name if {
	name := input.resource.owners[_]
}

deny contains msg if {
	not allow
	msg := sprintf("denied: %v", [input.user])
}

else_rule := 1 if {
	false
} else := 2

uses_self if data.authz.owners[_]
