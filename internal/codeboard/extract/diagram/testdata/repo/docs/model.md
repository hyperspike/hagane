# Model

Intro.

## Classes

```mermaid
classDiagram
  class Cart {
    +items List
    +add(Item item)
  }
  Cart <|-- SpecialCart
  Cart --> Item : holds
  Item : +price int
```

## Data

```mermaid
erDiagram
  ORDERS ||--o{ LINE_ITEMS : contains
  ORDERS {
    int id PK
  }
```

```mermaid
sequenceDiagram
  participant C as Client
  participant S as Server
  C->>S: request
  S-->>C: response
```

```dot
graph G { a -- b }
```

```mermaid
stateDiagram-v2
  [*] --> Idle
  Idle --> Busy : start
  state Busy {
    [*] --> Working
  }
```

```mermaid
pie title Pets
  "Dogs" : 3
```
