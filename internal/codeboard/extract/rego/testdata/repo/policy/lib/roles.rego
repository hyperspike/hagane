package lib.roles

import rego.v1

is_admin(user) if {
	user in known
}

known := {"alice", "bob"}
