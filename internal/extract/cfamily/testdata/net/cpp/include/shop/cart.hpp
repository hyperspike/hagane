#pragma once
#include "base.hpp"
#include <vector>

namespace shop {
struct Item { int price; };

/// A cart of items.
class Cart : public Base {
public:
    Cart();
    void add(const Item &item);
    int total() const;
    static int count;
    enum class State { Idle, Busy };

private:
    void recompute() { size_ = 0; audit(); }
    std::vector<Item> items_;
    int size_ = 0;
};
}
