// Entry for static/vendor/codemirror/codemirror.min.js, the Notes live editor's
// CodeMirror 6 bundle. Only the Markdown language is included: importing the
// language object directly (not markdown()) keeps lang-html, lang-css and
// lang-javascript out of the bundle.
export {
  EditorView, ViewPlugin, Decoration, WidgetType, keymap, placeholder,
} from "@codemirror/view";
export {
  EditorState, EditorSelection, StateField, StateEffect, Compartment, Annotation, Transaction, Prec,
  RangeSetBuilder,
} from "@codemirror/state";
export {
  history, historyKeymap, defaultKeymap, indentMore, indentLess, undo, redo,
} from "@codemirror/commands";
export {
  Language, syntaxTree, syntaxHighlighting, HighlightStyle, indentUnit,
} from "@codemirror/language";
export {
  markdownLanguage, insertNewlineContinueMarkup, deleteMarkupBackward,
} from "@codemirror/lang-markdown";
export { tags } from "@lezer/highlight";
