import cx from "classnames";
import type { FC } from "react";
import { Col, Row } from "react-bootstrap";
import { Link } from "react-router-dom";
import { LoadingIndicator } from "src/components/fragments";
import PerformerCard from "src/components/performerCard";
import SceneCard from "src/components/sceneCard";
import {
  ROUTE_PERFORMER_ADD,
  ROUTE_PERFORMERS,
  ROUTE_SCENES,
} from "src/constants";
import {
  PerformerSortEnum,
  SceneSortEnum,
  SortDirectionEnum,
  usePerformers,
  useScenes,
} from "src/graphql";

const CLASSNAME = "HomePage";
const CLASSNAME_SCENES = `${CLASSNAME}-scenes`;
const CLASSNAME_PERFORMERS = `${CLASSNAME}-performers`;
const CLASSNAME_EMPTY = `${CLASSNAME}-empty`;

const HomeComponent: FC = () => {
  const { data: sceneData, loading: loadingRecent } = useScenes({
    input: {
      page: 1,
      per_page: 20,
      sort: SceneSortEnum.CREATED_AT,
      direction: SortDirectionEnum.DESC,
    },
  });
  const { data: trendingData, loading: loadingTrending } = useScenes({
    input: {
      page: 1,
      per_page: 20,
      sort: SceneSortEnum.TRENDING,
      direction: SortDirectionEnum.DESC,
    },
  });
  const { data: performerData, loading: loadingPerformers } = usePerformers({
    input: {
      page: 1,
      per_page: 12,
      sort: PerformerSortEnum.CREATED_AT,
      direction: SortDirectionEnum.DESC,
    },
  });

  if (loadingRecent || loadingTrending || loadingPerformers)
    return <LoadingIndicator message="Loading..." />;

  const scenes = (sceneData?.queryScenes?.scenes ?? []).map((scene) => (
    <Col key={scene.id}>
      <SceneCard scene={scene} />
    </Col>
  ));
  const trendingScenes = (trendingData?.queryScenes?.scenes ?? []).map(
    (scene) => (
      <Col key={scene.id}>
        <SceneCard scene={scene} />
      </Col>
    ),
  );
  const performers = (performerData?.queryPerformers?.performers ?? []).map(
    (performer) => (
      <Col key={performer.id}>
        <PerformerCard performer={performer} />
      </Col>
    ),
  );

  const hasContent =
    performers.length > 0 || scenes.length > 0 || trendingScenes.length > 0;

  return (
    <div className={cx(CLASSNAME, "mx-4")}>
      {performers.length > 0 && (
        <>
          <h4>
            <Link to={ROUTE_PERFORMERS}>Recently added performers</Link>
          </h4>
          <Row className={CLASSNAME_PERFORMERS}>{performers}</Row>
        </>
      )}
      {trendingScenes.length > 0 && (
        <>
          <h4>
            <Link to={`${ROUTE_SCENES}?sort=trending`}>Trending scenes</Link>
          </h4>
          <Row className={CLASSNAME_SCENES}>{trendingScenes}</Row>
        </>
      )}
      {scenes.length > 0 && (
        <>
          <h4>
            <Link to={`${ROUTE_SCENES}?sort=created_at`}>
              Recently added scenes
            </Link>
          </h4>
          <Row className={CLASSNAME_SCENES}>{scenes}</Row>
        </>
      )}
      {!hasContent && (
        <div className={CLASSNAME_EMPTY}>
          <h4>Catalogue is ready</h4>
          <p>
            No records yet. Start with a performer, or browse once edits have
            been approved.
          </p>
          <Link className="btn btn-primary" to={ROUTE_PERFORMER_ADD}>
            Add a performer
          </Link>
        </div>
      )}
    </div>
  );
};

export default HomeComponent;
