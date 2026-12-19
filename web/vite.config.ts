import tailwindcss from "@tailwindcss/vite";
import solid from "vite-plugin-solid";
import { defineConfig, lazyPlugins } from "vite-plus";

export default defineConfig(({ mode }) => ({
  plugins: lazyPlugins(() => [tailwindcss(), solid({ ssr: false })]),
  resolve: {
    // `@/…` means src/, as tsconfig.json says.
    tsconfigPaths: true,
    // Without these, tests get Solid's server build, where nothing updates.
    ...(mode === "test" ? { conditions: ["development", "browser"] } : {}),
  },
  build: {
    // Fixed names keep the committed files from being renamed by every change.
    // The hub sends an ETag, so a browser still notices new content.
    rolldownOptions: {
      output: {
        entryFileNames: "assets/app.js",
        assetFileNames: (asset) =>
          asset.names.some((name) => name.endsWith(".css"))
            ? "assets/app.css"
            : "assets/[name][extname]",
      },
    },
    // The security policy refuses data: addresses, so every file stays a file.
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    // The licences of the npm packages whose code ends up in app.js.
    license: { fileName: "licenses.md" },
  },
  server: {
    // `vp dev` serves the page; the data comes from a hub running beside it.
    proxy: { "/api": "http://127.0.0.1:7071" },
  },
  test: {
    environment: "jsdom",
    include: ["src/**/*.test.{ts,tsx}"],
    // Not UTC, so a test notices a time that was never converted.
    env: { TZ: "Asia/Kolkata" },
  },
  // The format and lint settings are the ones of the solidui component library,
  // so a component copied from it passes as it is.
  fmt: {
    printWidth: 90,
    htmlWhitespaceSensitivity: "ignore",
    sortImports: { order: "asc" },
    sortTailwindcss: {
      stylesheet: "./src/styles.css",
      functions: ["clsx", "cn", "cva"],
      preserveWhitespace: false,
    },
    ignorePatterns: ["dist/**", "**/*.md", "**/*.css", "**/*.json", "pnpm-lock.yaml"],
  },
  lint: {
    env: { builtin: true },
    categories: { correctness: "warn" },
    jsPlugins: [
      { name: "vite-plus", specifier: "vite-plus/oxlint-plugin" },
      "eslint-plugin-solid",
    ],
    plugins: [
      "eslint",
      "typescript",
      "unicorn",
      "node",
      "promise",
      "import",
      "jsx-a11y",
      "oxc",
    ],
    ignorePatterns: ["dist/**"],
    settings: {
      // Solid writes `for` on a <label>, where React writes `htmlFor`.
      "jsx-a11y": { attributes: { for: ["htmlFor", "for"] } },
    },
    rules: {
      "vite-plus/prefer-vite-plus-imports": "error",

      // Only src/api.ts may talk to the hub (see the override below).
      "no-restricted-globals": [
        "error",
        "fetch",
        "XMLHttpRequest",
        "WebSocket",
        "EventSource",
      ],

      "solid/jsx-no-duplicate-props": 2,
      "solid/jsx-no-undef": [2, { typescriptEnabled: true }],
      "solid/jsx-uses-vars": 2,
      "solid/no-unknown-namespaces": 0,
      // Log text is untrusted: it may only reach the page as text.
      "solid/no-innerhtml": [2, { allowStatic: false }],
      "solid/jsx-no-script-url": 2,
      "solid/components-return-once": 1,
      "solid/no-destructure": 2,
      "solid/prefer-for": 2,
      "solid/reactivity": 1,
      "solid/event-handlers": 1,
      "solid/imports": 1,
      "solid/style-prop": 1,
      "solid/no-react-deps": 1,
      "solid/no-react-specific-props": 1,
      "solid/self-closing-comp": 1,

      "no-unused-vars": ["warn", { ignoreRestSiblings: true }],
      // The library's components put ARIA roles on divs and SVGs on purpose.
      "jsx-a11y/prefer-tag-over-role": "off",
    },
    overrides: [
      { files: ["src/api.ts"], rules: { "no-restricted-globals": "off" } },
      // Solid assigns `ref={el}` variables, which this rule cannot see.
      { files: ["**/*.tsx"], rules: { "no-unassigned-vars": "off" } },
      // Tests read signals outside a tracked scope to assert on their value.
      { files: ["**/*.test.ts", "**/*.test.tsx"], rules: { "solid/reactivity": "off" } },
    ],
    options: { typeAware: true, typeCheck: true, denyWarnings: true },
  },
}));
