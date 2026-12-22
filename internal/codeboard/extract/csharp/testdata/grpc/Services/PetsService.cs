namespace Shop.Services;

public class PetsService : PetService.PetServiceBase
{
    public override Task<Pet> GetPet(Pet request, ServerCallContext context) => Task.FromResult(request);

    public override Task ListPets(Pet request, IServerStreamWriter<Pet> stream, ServerCallContext context) => Task.CompletedTask;
}
