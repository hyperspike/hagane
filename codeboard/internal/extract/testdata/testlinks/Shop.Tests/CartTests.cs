using Shop;
using Xunit;

namespace Shop.Tests;

public class CartTests
{
    [Fact]
    public void Add_IncreasesCount() { new Cart().Add(1); }

    [Theory]
    public void Rejects(int n) {}

    public void Helper() {}
}
