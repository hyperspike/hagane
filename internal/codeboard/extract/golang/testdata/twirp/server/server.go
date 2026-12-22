package server

import (
	"context"

	"example.com/pets/rpc/pets"
)

type Pets struct{}

func (Pets) GetPet(ctx context.Context, p *pets.Pet) (*pets.Pet, error)   { return p, nil }
func (Pets) ListPets(ctx context.Context, p *pets.Pet) (*pets.Pet, error) { return p, nil }
