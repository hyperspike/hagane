local Cart = require("shop.cart")

describe("Cart", function()
  it(":add", function()
    Cart.new():add(1)
  end)

  it("keeps working when empty", function()
    assert.are.equal(0, #Cart.new().items)
  end)
end)
