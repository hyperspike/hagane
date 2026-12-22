local function quote(n)
  return n * 100
end

return {
  quote = quote,
  --- Rounds to the nearest step.
  round = function(x, step)
    return math.floor(x / step + 0.5) * step
  end,
}
