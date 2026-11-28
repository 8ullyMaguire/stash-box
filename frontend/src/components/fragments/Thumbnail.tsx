import cx from "classnames";
import type { FC } from "react";
import { initialsOf } from "src/utils";

interface Props {
  image?: string;
  size?: 600 | 300;
  alt?: string | null;
  className?: string;
  orientation?: "portrait" | "landscape";
}

const doubleSize = {
  300: 600,
  600: 1280,
};

export const Thumbnail: FC<Props> = ({
  image,
  size,
  alt,
  className,
  orientation = "landscape",
}) =>
  image ? (
    <img
      alt={alt ?? ""}
      className={className}
      loading="lazy"
      src={image + (size ? `?size=${size}` : "")}
      srcSet={
        size ? `${image}?size=${doubleSize[size]} ${doubleSize[size]}w` : ""
      }
    />
  ) : (
    <div
      className={cx(className, "Thumbnail-empty")}
      style={{ aspectRatio: orientation === "landscape" ? "16/9" : "2/3" }}
    >
      <span className="Thumbnail-monogram" aria-hidden="true">
        {initialsOf(alt)}
      </span>
      <span className="Thumbnail-caption" aria-hidden="true">
        No image
      </span>
    </div>
  );
