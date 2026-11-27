package graph

import "context"

type queryResolver struct{}

func (r *queryResolver) Cart(ctx context.Context, id string) (*Cart, error) { return nil, nil }

type mutationResolver struct{}

func (r *mutationResolver) AddItem(ctx context.Context, cartID, sku string) (*Cart, error) {
	return nil, nil
}

type cartResolver struct{}

func (r *cartResolver) Items(ctx context.Context, obj *Cart, first *int) ([]string, error) {
	return nil, nil
}

type Cart struct{}
