local Cart = {}
Cart.__index = Cart

function Cart.new()
  return setmetatable({ items = {} }, Cart)
end

function Cart:add(item)
  table.insert(self.items, item)
end

local function total(items)
  return #items
end

Cart.total = total

return Cart
