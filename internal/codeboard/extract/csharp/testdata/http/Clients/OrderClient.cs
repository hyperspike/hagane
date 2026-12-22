namespace Shop.Clients;

public class OrderClient
{
    private readonly HttpClient _http;
    private const string BaseUrl = "https://shop.example";

    public Task<Order> Get(int id) => _http.GetFromJsonAsync<Order>($"api/v2/orders/{id}");

    public Task<HttpResponseMessage> Create(Order order) => _http.PostAsJsonAsync(BaseUrl + "/api/v2/orders", order);

    public Task<HttpResponseMessage> RemovePet(int id) =>
        _http.SendAsync(new HttpRequestMessage(HttpMethod.Delete, $"{BaseUrl}/api/pets/{id}"));
}
