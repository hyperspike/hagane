package authz_test

import data.authz

test_allow_admin if {
	authz.allow with input as {"user": "alice"}
}
