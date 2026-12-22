namespace Shop.Clients;

public interface IPetsApi
{
    [Get("/api/pets/{id}")]
    Task<Pet> GetPet(int id);
}
