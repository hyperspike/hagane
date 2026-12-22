set(CORE_SOURCES
  cart.c
  item.c
)

# The core library.
add_library(shop_core STATIC ${CORE_SOURCES})
add_library(Shop::core ALIAS shop_core)
target_sources(shop_core PRIVATE ${CMAKE_CURRENT_SOURCE_DIR}/extra.c $<$<CONFIG:Debug>:debug.c>)
shop_warnings(shop_core)
target_compile_definitions(shop_core PRIVATE BACKEND=${SHOP_BACKEND})

add_executable(shop main.cpp)
target_link_libraries(shop PRIVATE Shop::core Threads::Threads)
shop_log("configured")

add_custom_target(docs COMMAND ${CMAKE_SOURCE_DIR}/scripts/docs.sh)
