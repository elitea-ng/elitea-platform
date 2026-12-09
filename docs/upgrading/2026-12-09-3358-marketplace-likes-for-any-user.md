# Marketplace likes: any signed-in user may like a listed item (#3358)

**What changes.** The like and unlike routes
(`/social/like/prompt_lib/{project}/{application|skill}/{id}`) admit, on the
public project only (`ELITEA_AI_PROJECT_ID`), any signed-in user whose account
is not suspended, when the id is the public twin of an agent or skill that is
listed on the Marketplace with a live version. Before, these routes admitted
only members of the public project, so likes from everybody else were refused
and the Marketplace heart stayed empty.

Nothing else opens up. Every other social route of the public project, a like
of any other public-project entity, and the like routes of every other project
still require project membership. A suspended account or a suspended public
project is refused as before.

**Who is affected.** Deployments whose users browse the Marketplace without
being members of the public project. The public project's `social_likes` table
now receives rows from those users.

**What to do.** Nothing.
