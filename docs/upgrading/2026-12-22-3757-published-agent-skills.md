# Marketplace runs: a published agent now runs with its skills (#3757)

A conversation with an agent from the Marketplace (**Try in chat**, or the agent added to a chat from the catalogue) used to start without the skills the agent was published with, because the catalogue entry holds no skill rows. A run now reads the skills from the publisher's own published version, in the publisher's project, and adds them to the run. They are the frozen texts of the publish, so editing a skill later does not change a published agent.

Who is affected: runs of a published agent from another project. Answers can change, because the skills' rules now apply. Nothing to configure and no migration. The skill text is read at the start of each run and is not copied into the catalogue; an agent whose publisher version is no longer published runs without skills, as before. Toolkits of the agent are still not carried.
