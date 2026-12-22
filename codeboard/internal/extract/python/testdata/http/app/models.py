from pydantic import BaseModel


class Pet(BaseModel):
    id: int
    name: str


class NewPet(BaseModel):
    name: str


class Internal:
    pass
