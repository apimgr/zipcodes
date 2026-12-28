# Frontend Rules (PART 16)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never replace server-rendered pages or core form flows with client-side rendering.
- Never hide a required action behind JavaScript or change state through GET.
- Never use inline CSS/JS, inline event handlers, JavaScript alerts, unsafe HTML sinks, or a frontend framework.
- Never use bare element/ID selectors to style a component, undocumented classes, unlayered project CSS, or hard-coded design values outside the token layer.
- Never remove visible focus, semantic controls, accessible names, reduced-motion support, or RTL behavior.
- Never render untrusted content without contextual escaping and the specified sanitization.

## CRITICAL - ALWAYS DO
- Build and verify the server-rendered link/form/POST path first; JavaScript may enhance it, not replace it.
- Use semantic HTML, mobile-first responsive layout, keyboard-operable controls, WCAG AA contrast, screen-reader announcements, and accessible labels/errors.
- Support dark, light, and automatic themes through shared tokens; dark is the default. Preserve direction-aware RTL layout and localized text.
- Keep one canonical page shell, one shared container per page, and the page/component classes documented in AI.md and IDEA.md.
- Use the CSS layer order `reset, tokens, base, components, pages, utilities`; reset box sizing, margins, and padding. Put literals in `tokens`, shared component internals in `components`, placement in `pages`, and narrow helpers in `utilities`.
- Use logical properties for direction-dependent layout. Reuse existing tokens, components, and classes before introducing new ones.
- Keep every visible template class styled or explicitly covered by the documented hook/vendor exception. Keep CSS and JavaScript budgets and file allowlists.
- Keep project JavaScript external, progressive, bounded, and safe: no `innerHTML`, `insertAdjacentHTML`, `document.write`, `eval`, or `new Function`.
- Localize human-facing strings through the six locale files and verify literal Go/template/JavaScript translation references.
- Make private, visitor-specific, consent, token, and error responses cache-safe; public offline caching must use the documented rendered variant and purge rules.

## KEY DECISIONS
| Question | Answer | Spec Reference |
|---|---|---|
| How does a no-JS visitor use core flows? | Server-rendered links and POST forms. | PART 16 |
| What is the default theme? | Dark. | PART 16 |
| Where does the `<main>` flex rule live? | `.site-main` in the base layer; do not use a bare `main` selector. | PART 16 |

For complete details, see AI.md PART 16.
