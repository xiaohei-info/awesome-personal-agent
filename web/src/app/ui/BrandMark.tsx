import { BRAND_MARK } from "../strings";

/** The APA logo in the sidebar and on the sign-in page. This is the only place it is drawn: to change the logo, change
 *  what this returns (for example an inline SVG) and the `.brand .mark` box in styles.css. */
export function BrandMark() {
  return (
    <span className="mark" aria-hidden="true">
      {BRAND_MARK}
    </span>
  );
}
