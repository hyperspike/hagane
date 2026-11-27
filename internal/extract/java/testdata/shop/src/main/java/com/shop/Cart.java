package com.shop;

import com.shop.model.Item;
import com.shop.util.*;
import static com.shop.util.Money.format;

/**
 * A cart of items.
 * @author someone
 */
@Audited
public class Cart extends Base implements Priced {
    private final List<Item> items = new ArrayList<>();
    private Pricer pricer;
    static int count;

    public Cart(Pricer p) {
        this.pricer = p;
    }

    /** Adds an item. */
    @Override
    public int add(Item item, int count) {
        items.add(item);
        recompute();
        var other = new Cart(pricer);
        other.total();
        pricer.quote(item).round();
        String home = System.getenv("SHOP_HOME");
        Helper.assist();
        audit();
        // NOTE: totals are cached.
        return format(total()) + Cart.count + count;
    }

    int total() { return State.BUSY.ordinal(); }

    private void recompute() {}

    enum State { IDLE, BUSY }

    record Line(Item item, int qty) {
        int cost() { return item.price() * qty; }
    }
}
