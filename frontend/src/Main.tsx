import { faBell as faBellOutlined } from "@fortawesome/free-regular-svg-icons";
import { faBell, faBook, faUser } from "@fortawesome/free-solid-svg-icons";
import { type FC, useEffect, useMemo, useRef } from "react";
import { Badge, Nav, Navbar } from "react-bootstrap";
import { Link, NavLink, useLocation, useNavigate } from "react-router-dom";
import { Icon } from "src/components/fragments";
import SearchField, { SearchType } from "src/components/searchField";
import ThemeSwitcher from "src/components/themeSwitcher";
import {
  ROUTE_ACTIVATE,
  ROUTE_ARCHIVE,
  ROUTE_AUDITS,
  ROUTE_CURATION,
  ROUTE_CURATION_LINT_DEFINITIONS,
  ROUTE_DRAFTS,
  ROUTE_EDITS,
  ROUTE_ELO_LEADERBOARD,
  ROUTE_FORGOT_PASSWORD,
  ROUTE_HOME,
  ROUTE_IDENTIFICATION,
  ROUTE_IMAGE_REVIEW,
  ROUTE_IMAGE_TYPES,
  ROUTE_LOGIN,
  ROUTE_LOGOUT,
  ROUTE_METRICS,
  ROUTE_NOTIFICATIONS,
  ROUTE_PERFORMERS,
  ROUTE_REGISTER,
  ROUTE_RESET_PASSWORD,
  ROUTE_SCENES,
  ROUTE_SITES,
  ROUTE_STUDIOS,
  ROUTE_TAGS,
  ROUTE_USERS,
} from "src/constants/route";
import { useConfig, useUnreadNotificationsCount } from "src/graphql";
import { useAuth } from "src/hooks";
import {
  canEdit,
  canModerate,
  canVote,
  isAdmin,
  setCachedUser,
  userHref,
} from "src/utils";
import { getCredentialsSetting, getPlatformURL } from "src/utils/createClient";
import AuthContext from "./context";

interface Props {
  children?: React.ReactNode;
}

const Main: FC<Props> = ({ children }) => {
  const location = useLocation();
  const navigate = useNavigate();
  const { loading, user } = useAuth();
  const { data: unreadNotifications } = useUnreadNotificationsCount(!user);
  const unreadCounts = unreadNotifications?.getUnreadNotificationCount;
  const notificationCount = unreadCounts?.total || null;
  const hasUrgent = (unreadCounts?.urgent ?? 0) > 0;
  const { data: configData, loading: configLoading } = useConfig();
  // A guest must not be redirected while the config query is still in flight:
  // otherwise a cold load bounces to /login even when public_access is on.
  const publicAccess = configData?.getConfig.public_access ?? false;

  // A signed guest identity lets an anonymous visitor vote while the tier allows
  // it. It is minted once per anonymous page load and never creates a user row.
  const guestMinted = useRef(false);
  useEffect(() => {
    if (guestMinted.current || loading || configLoading || user || !publicAccess) return;
    guestMinted.current = true;
    fetch(`${getPlatformURL()}guest`, {
      method: "POST",
      credentials: "same-origin",
    }).catch(() => {
      guestMinted.current = false;
    });
  }, [loading, configLoading, user, publicAccess]);

  const guidelinesURL = configData?.getConfig.guidelines_url;

  useEffect(() => {
    if (loading || configLoading || user || publicAccess) return;

    if (
      location.pathname !== ROUTE_ACTIVATE &&
      location.pathname !== ROUTE_REGISTER &&
      location.pathname !== ROUTE_LOGIN &&
      location.pathname !== ROUTE_FORGOT_PASSWORD &&
      location.pathname !== ROUTE_RESET_PASSWORD
    ) {
      const redirect =
        location.pathname === "/"
          ? ""
          : `?redirect=${encodeURIComponent(location.pathname)}`;
      navigate(`${ROUTE_LOGIN}${redirect}`);
    }
  }, [loading, configLoading, user, publicAccess, location, navigate]);

  const contextValue = useMemo(
    () => ({
      authenticated: user !== undefined,
      user,
    }),
    [user],
  );

  if (!contextValue.authenticated)
    return (
      <AuthContext.Provider value={contextValue}>
        {children}
      </AuthContext.Provider>
    );

  const handleLogout = async () => {
    const res = await fetch(`${getPlatformURL()}logout`, {
      credentials: getCredentialsSetting(),
    });
    setCachedUser();
    if (res.ok) window.location.href = ROUTE_LOGIN;
    return false;
  };

  const renderUserNav = () =>
    contextValue.authenticated &&
    contextValue.user && (
      <>
        <ThemeSwitcher />
        {/* One link, not a button inside a link. The nested pair was two interactive controls in one
            tab stop with no accessible name between them (`button-name` and `link-name`, both critical):
            a screen reader announced "link, button" and nothing about where it goes. The count is part of
            the name now, so "Notifications, 3 unread" is what a reader hears rather than a bare bell. */}
        <Link
          to={ROUTE_NOTIFICATIONS}
          className="NotificationBadge"
          aria-label={
            notificationCount
              ? `Notifications, ${notificationCount} unread`
              : "Notifications"
          }
        >
          <Icon icon={notificationCount ? faBell : faBellOutlined} />
          {notificationCount && (
            <Badge bg={hasUrgent ? "danger" : "primary"} className="ms-1">
              {notificationCount}
            </Badge>
          )}
        </Link>
        <NavLink
          to={userHref(contextValue.user)}
          className="nav-link ms-auto me-2"
        >
          <Icon icon={faUser} className="me-2" />
          {contextValue.user.name}
        </NavLink>
        {isAdmin(user) && (
          <>
            <NavLink to={ROUTE_USERS} className="nav-link">
              Users
            </NavLink>
            {/* The link and the route agree with the schema: the query behind this page
                needs ADMIN, so the entry is shown to exactly the people who can read it
                rather than to everybody and then refused. */}
            <NavLink to={ROUTE_METRICS} className="nav-link">
              Metrics
            </NavLink>
            {/* The detector registry is ADMIN at the schema, like Metrics, so it is
                shown here rather than inside the curation area -- the board is a
                curator's work list and this is the table an operator edits. */}
            <NavLink to={ROUTE_CURATION_LINT_DEFINITIONS} className="nav-link">
              Detectors
            </NavLink>
          </>
        )}
        <NavLink
          to={ROUTE_LOGOUT}
          onClick={handleLogout}
          className="nav-link me-4"
        >
          Logout
        </NavLink>
      </>
    );

  return (
    <div>
      <Navbar bg="dark" variant="dark" className="px-4">
        <Nav className="me-auto">
          <NavLink to={ROUTE_HOME} className="nav-link">
            Home
          </NavLink>
          <NavLink to={ROUTE_PERFORMERS} className="nav-link">
            Performers
          </NavLink>
          <NavLink to={ROUTE_SCENES} className="nav-link">
            Scenes
          </NavLink>
          <NavLink to={ROUTE_STUDIOS} className="nav-link">
            Studios
          </NavLink>
          <NavLink to={ROUTE_TAGS} className="nav-link">
            Tags
          </NavLink>
          <NavLink to={ROUTE_EDITS} className="nav-link">
            Edits
          </NavLink>
          {/* Identification board. Ungated, deliberately: the board READS at READ
              (listOpenIdentificationQueries is @hasRole(READ)) and only
              CONTRIBUTES at VOTE, so gating the entry on canVote would hide it
              from exactly the read-only users it is most useful to. The vote
              button inside is gated instead -- see IdentificationQuery.tsx. */}
          <NavLink to={ROUTE_IDENTIFICATION} className="nav-link">
            Identify
          </NavLink>
          {/* Leaderboard. Ungated: eloLeaderboard is @hasRole(READ). It used to
              live inside the canVote-gated Curation entry, so a read-only user
              could not see a leaderboard at all -- the SPEC 7.26 defect again,
              this time shipped inside a "growth" list. */}
          <NavLink to={ROUTE_ELO_LEADERBOARD} className="nav-link">
            Leaderboard
          </NavLink>
          <NavLink to={ROUTE_ARCHIVE} className="nav-link">
            Archive
          </NavLink>
          {/* Curation is gated on canVote because the matchup query requires the
              VOTE role; showing the link to someone without it would land them on
              an "not authorized" page they cannot leave. The dashboard and the
              streak both work at READ, so this is the one entry point that needs
              the check. */}
          {canVote(user) && (
            <NavLink to={ROUTE_CURATION} className="nav-link">
              Curation
            </NavLink>
          )}
          {canEdit(user) && (
            <NavLink to={ROUTE_DRAFTS} className="nav-link">
              Drafts
            </NavLink>
          )}
          <NavLink to={ROUTE_SITES} className="nav-link">
            Sites
          </NavLink>
          {isAdmin(user) && (
            <NavLink to={ROUTE_AUDITS} className="nav-link">
              Audits
            </NavLink>
          )}
          {isAdmin(user) && (
            <NavLink to={ROUTE_IMAGE_TYPES} className="nav-link">
              Image Types
            </NavLink>
          )}
          {canModerate(user) && (
            <NavLink to={ROUTE_IMAGE_REVIEW} className="nav-link">
              Image Review
            </NavLink>
          )}
          {guidelinesURL && (
            <a
              href={guidelinesURL}
              target="_blank"
              rel="noopener noreferrer"
              className="nav-link"
            >
              <Icon icon={faBook} className="mx-2" />
              Guidelines
            </a>
          )}
        </Nav>
        <Nav className="align-items-center">
          {contextValue.authenticated && renderUserNav()}
          <SearchField searchType={SearchType.Combined} nav showAllLink />
        </Nav>
      </Navbar>
      <AuthContext.Provider value={contextValue}>
        <main className="MainContent container-fluid">{children}</main>
      </AuthContext.Provider>
    </div>
  );
};

export default Main;
