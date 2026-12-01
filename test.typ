// A 16:10 aspect ratio is exactly 25.6cm by 16.0cm
#set page(
  width: 25.6cm,
  height: 16.0cm,
  margin: (x: 2cm, y: 1.5cm),
  fill: rgb("#111215"),
)

#set text(
  font: "Liberation Sans",
  size: 22pt,
  fill: rgb("#eeeeee"),
)

#let slide(title, body) = {
  block(width: 100%, height: 100%)[
    #v(0.5cm)
    #text(weight: "bold", size: 32pt, fill: rgb("#4da6ff"))[#title]
    #v(1cm)
    #line(length: 100%, stroke: 1pt + rgb("#333a42"))
    #v(1cm)
    #body
  ]
}

// Slide 1: Title
#align(center + horizon)[
  #text(size: 40pt, weight: "bold", fill: rgb("#4da6ff"))[Building Scalable Systems]
  #v(1cm)
  #text(size: 24pt, fill: rgb("#aaaaaa"))[Architecture Framework Strategy]
  #v(0.5cm)
  #text(size: 18pt, fill: rgb("#777777"))[John Doe --- June 2026]
]

#pagebreak()

// Slide 2: Main Content
#slide("Core Architectural Pillars")[
  *Horizontal Scaling*
  - Stateless application nodes distributed via high-performance ingress proxies.
  - Dynamic discovery registry with health assertions.

  *Decoupled Storage Topologies*
  - Isolated read-replicas with bounded eventual consistency.
  - Distributed memory caching layers mapping hot application state.
]

#pagebreak()

// Slide 3: Conclusion / Q&A
#slide("Strategic Next Steps")[
  #v(0.5cm)
  #list(
    [Deploy synthetic load topologies across test boundaries.],
    [Validate eventual consistency bounds under severe partition scenarios.],
    [Open floor for architectural review and stakeholder questions.],
  )
]

#pagebreak()

// Slide 4: Lorem ipsum
#slide("Lorem Ipsum")[
  #v(0.5cm)
  #lorem(15)
]
