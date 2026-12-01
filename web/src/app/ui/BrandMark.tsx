/** The APA logo ("Keystone": an A-shaped doorway with a vermilion dot) in the sidebar and on the sign-in page. This is
 *  the only place it is drawn. Its colours are the `--logo-ink` and `--logo-seal` tokens (styles.css), which switch to
 *  the dark version on night surfaces and in the dark theme. The same mark is in site/index.html and the favicons. */
export function BrandMark() {
  return (
    <svg className="mark" viewBox="0 0 64 64" aria-hidden="true" focusable="false">
      <path
        d="M 23.2 8 L 40.8 8 Q 43.6 8 44.5 10.7 L 57.6 52.8 Q 58.3 56 55.1 56 L 48.0 56 Q 45.8 56 45.2 53.9 L 36.1 26.0 C 33.9 19.0 30.1 19.0 27.9 26.0 L 18.8 53.9 Q 18.2 56 16.0 56 L 8.9 56 Q 5.7 56 6.4 52.8 L 19.5 10.7 Q 20.4 8 23.2 8 Z"
        fill="var(--logo-ink)"
      />
      <circle cx="32" cy="44.5" r="7.5" fill="var(--logo-seal)" />
    </svg>
  );
}
