// Package server serves the cart and stock services.
package server

import "example.com/shop/gen/shop/v1/shopv1connect"

type cart struct{}

func (cart) Add(*shopv1connect.Req) (*shopv1connect.Res, error)  { return nil, nil }
func (cart) List(*shopv1connect.Req) (*shopv1connect.Res, error) { return nil, nil }

type stock struct{}

func (*stock) Reserve(int) error { return nil }
