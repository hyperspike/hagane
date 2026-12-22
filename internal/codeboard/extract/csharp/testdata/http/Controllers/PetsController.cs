namespace Shop.Controllers;

[ApiController]
[Route("api/[controller]")]
public class PetsController : ControllerBase
{
    [HttpGet("{id:int}", Name = "getPet")]
    public ActionResult<Pet> Get(int id) => null;

    [HttpPost]
    public IActionResult Create(Pet pet) => null;

    [HttpGet("[action]")]
    public IActionResult SearchAsync(string q) => null;

    [Route("/legacy/pets/{id?}")]
    [AcceptVerbs("GET", "HEAD")]
    public IActionResult Legacy(int? id) => null;

    [HttpGet("files/{**path}")]
    public IActionResult Files(string path) => null;

    [SwaggerOperation(OperationId = "deletePet")]
    [HttpDelete("{id}")]
    public IActionResult Delete(int id) => null;
}
