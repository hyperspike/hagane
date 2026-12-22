package deploy

import (
	"strings"
	"example.com/infra/lib"
	shop "example.com/shop"
)

// #Service is a deployable service.
#Service: lib.#Named & {
	// port it listens on
	port: #Port
	scale: replicas
	tags: [...string]
	_secret: "hunter2"
	let p = port
	env: {
		PORT: strings.ToUpper("\(p)")
	}
}

web: #Service & {
	name: "web"
	port: 8080
	cart: shop.#Cart
	for k, v in {a: 1} {
		"x\(k)": v
	}
}
