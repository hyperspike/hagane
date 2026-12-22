export function getPet(id: string) {
  return fetch(`/v1/pets/${id}`)
}

export function createPet() {
  return fetch('/v1/pets', { method: 'POST' })
}
