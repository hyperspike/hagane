var builder = WebApplication.CreateBuilder(args);
var app = builder.Build();

var api = app.MapGroup("/api/v2");
var orders = api.MapGroup("orders");
orders.MapGet("/{id}", (int id) => OrderStore.Find(id)).WithName("getOrder");
orders.MapPost("/", Handlers.CreateOrder);
app.MapMethods("/ping", new[] { "GET", "HEAD" }, () => "pong");

app.Run();

static class OrderStore
{
    public static object Find(int id) => null;
}

static class Handlers
{
    public static object CreateOrder() => null;
}
