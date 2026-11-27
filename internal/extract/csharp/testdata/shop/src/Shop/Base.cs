namespace Shop.Orders
{
    public abstract class Base
    {
        protected void Audit() {}
    }

    public interface IPriced { int Total(); }

    static class Helper { public static void Assist() {} }
}
