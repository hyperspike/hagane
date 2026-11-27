namespace Shop.Services;

public class PetsClient
{
    private readonly PetService.PetServiceClient _client;

    public PetsClient(PetService.PetServiceClient client)
    {
        _client = client;
    }

    public async Task<Pet> Get(Pet p) => await _client.GetPetAsync(p);

    public void Stream(GrpcChannel channel)
    {
        var direct = new PetService.PetServiceClient(channel);
        direct.ListPets(new Pet());
    }
}
