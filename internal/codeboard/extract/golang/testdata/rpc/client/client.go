// Package client calls the cart service.
package client

import "example.com/shop/gen/shop/v1/shopv1connect"

// Add adds to the cart over RPC.
func Add() error {
	_, err := shopv1connect.NewCartServiceClient().Add(nil)
	return err
}
