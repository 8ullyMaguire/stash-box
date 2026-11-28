import cx from "classnames";
import type { FC } from "react";
import { Card } from "react-bootstrap";
import { Link } from "react-router-dom";
import {
  FavoriteStar,
  GenderIcon,
  PerformerName,
  Thumbnail,
} from "src/components/fragments";
import type { ImageFragment, Performer } from "src/graphql";
import { performerHref } from "src/utils";

type CardImage = Pick<ImageFragment, "url" | "width" | "height">;

type PerformerType = Pick<
  Performer,
  "id" | "name" | "gender" | "is_favorite" | "deleted"
> & {
  images: CardImage[];
};

interface PerformerCardProps {
  performer: PerformerType;
  className?: string;
}

const CLASSNAME = "PerformerCard";
const CLASSNAME_IMAGE = `${CLASSNAME}-image`;
const CLASSNAME_STAR = `${CLASSNAME}-star`;
const CLASSNAME_LABEL = `${CLASSNAME}-label`;
const CLASSNAME_NOIMAGE = `${CLASSNAME}-noimage`;

const PerformerCard: FC<PerformerCardProps> = ({ className, performer }) => {
  const hasImage = Boolean(performer.images[0]?.url);

  return (
    <Card className={cx(CLASSNAME, className)} data-has-image={hasImage}>
      <Link to={performerHref(performer)}>
        <div className={CLASSNAME_IMAGE}>
          <Thumbnail
            image={performer.images[0]?.url}
            alt={performer.name}
            size={300}
            orientation="portrait"
          />
          <FavoriteStar
            entity={performer}
            entityType="performer"
            className={CLASSNAME_STAR}
          />
        </div>
        <Card.Footer>
          <h5
            className={cx(
              "my-1",
              CLASSNAME_LABEL,
              !hasImage && CLASSNAME_NOIMAGE,
            )}
          >
            <GenderIcon gender={performer.gender} />
            <PerformerName performer={performer} />
          </h5>
        </Card.Footer>
      </Link>
    </Card>
  );
};

export default PerformerCard;
