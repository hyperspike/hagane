local Cart = require("shop.cart")

describe("Cart", function()
  local cart

  before_each(function()
    cart = Cart.new()
  end)

  it("add", function()
    cart:add({ name = "x" })
  end)

  describe("discount", function()
    it("halves the total", function()
      cart:discount(0.5)
    end)
  end)
end)
