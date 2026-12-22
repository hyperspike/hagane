# Adds warning flags to a target.
function(shop_warnings target)
  target_compile_options(${target} PRIVATE -Wall)
endfunction()
