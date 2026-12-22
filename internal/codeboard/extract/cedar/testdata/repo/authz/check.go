package authz

const viewAction = `App::Action::"view"`

func check() string { return "App::Action::\"edit\"" + viewAction }
