cmake_minimum_required(VERSION 3.20)
project(shop C CXX)

list(APPEND CMAKE_MODULE_PATH "${CMAKE_CURRENT_SOURCE_DIR}/cmake")
include(Warnings)
include(cmake/helpers.cmake)

# Build the tests.
option(SHOP_TESTS "Build the unit tests" ON)
set(SHOP_BACKEND "sqlite" CACHE STRING "Storage backend")

add_subdirectory(src)
if(SHOP_TESTS)
  add_subdirectory(tests)
endif()

configure_file(config.h.in config.h)
set(ENV{SHOP_MODE} "dev")
message(STATUS "home $ENV{HOME_DIR}")
