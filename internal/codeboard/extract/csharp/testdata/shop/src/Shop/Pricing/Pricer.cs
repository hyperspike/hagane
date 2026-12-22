namespace Shop.Pricing;

public class Pricer
{
    public Quote Quote(Shop.Models.Item item) => new Quote();
}

public class Quote { public int Round() => 0; }
