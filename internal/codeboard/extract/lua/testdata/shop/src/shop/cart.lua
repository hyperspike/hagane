local pricing = require("shop.pricing")
local insert = table.insert

local MAX_ITEMS = 50
local defaults = { currency = "EUR", rounding = { step = 5 } }

local Cart = {}
Cart.__index = Cart

---Creates an empty cart.
---@return Cart
function Cart.new()
  local self = setmetatable({ items = {} }, Cart)
  return self
end

--- Adds an item.
-- @param item the item
function Cart:add(item)
  if #self.items >= MAX_ITEMS then
    error("full")
  end
  insert(self.items, item)
  self:recompute()
end

function Cart:recompute()
  -- NOTE: totals are recomputed on every change.
  self.total = pricing.quote(#self.items) * rate()
end

function Cart:discount(pct)
  self.total = self.total * (1 - pct)
end

local function apply(obj)
  obj:discount(0.1)
  shop_helper()
end

function rate()
  return tonumber(os.getenv("SHOP_RATE") or "1")
end

Cart.apply = apply

return Cart
