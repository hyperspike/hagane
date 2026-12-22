namespace Shop.Orders;

public partial class Cart
{
    private void Recompute() { Count = Total(); }
}
