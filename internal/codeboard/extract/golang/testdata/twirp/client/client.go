package client

import (
	"context"

	"example.com/pets/rpc/pets"
)

func Fetch(ctx context.Context) (*pets.Pet, error) {
	c := pets.NewPetServiceProtobufClient("http://localhost:8080")
	return c.GetPet(ctx, &pets.Pet{})
}
