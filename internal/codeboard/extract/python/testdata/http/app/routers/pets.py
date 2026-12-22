from fastapi import APIRouter

from app.models import NewPet, Pet

router = APIRouter(prefix="/pets", tags=["pets"])


@router.get("/{pet_id}")
def get_pet(pet_id: int) -> Pet:
    return Pet(id=pet_id, name="x")


@router.post("")
def create_pet(pet: NewPet) -> Pet:
    return Pet(id=1, name=pet.name)


@router.api_route("/{pet_id}/photo", methods=["GET", "PUT"])
def photo(pet_id: int):
    return None


@router.get("/files/{file_path:path}")
def files(file_path: str):
    return None
