using Shop.Orders;
using Shop.Pricing;

namespace Shop.Tests;

public class CartTests
{
    [Fact]
    public void Adds()
    {
        Cart cart = new Cart(new Pricer());
        cart.Add(null);
    }
}
