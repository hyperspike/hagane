#pragma once
#include "base.hpp"
#include <vector>

namespace shop {
struct Item { int price; };

class Pricer {
public:
    int quote(const Item &item) const;
};

Pricer &defaultPricer();

/// A cart of items.
class Cart : public Base {
public:
    Cart();
    void add(const Item &item);
    int total() const;
    static int count;
    enum class State { Idle, Busy };

    struct Line;

private:
    void recompute() { size_ = 0; audit(); }
    Pricer pricer_;
    std::vector<Item> items_;
    int size_ = 0;
};
}
