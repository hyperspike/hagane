export async function getPet(name: string) {
  const res = await fetch("/twirp/shop.v1.PetService/GetPet", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ name }),
  });
  return res.json();
}
