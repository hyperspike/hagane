using System;
using Shop.Models;
using Pr = Shop.Pricing.Pricer;

namespace Shop.Orders;

/// <summary>A cart of <see cref="Item"/>s.</summary>
[Audited]
public partial class Cart : Base, IPriced
{
    private readonly List<Item> _items = new();
    private Pr _pricer;
    public int Count { get; set; }

    public Cart(Pr p) : base() { _pricer = p; }

    /// <summary>Adds an item.</summary>
    public int Add(Item item, int count = 1)
    {
        _items.Add(item);
        Recompute();
        var other = new Cart(_pricer);
        other.Total();
        _pricer.Quote(item).Round();
        Helper.Assist();
        Audit();
        var home = Environment.GetEnvironmentVariable("SHOP_HOME");
        // NOTE: counts are cached.
        return Total() + Count + count;
    }

    public int Total() => State.Busy.GetHashCode();

    enum State { Idle, Busy }
}
