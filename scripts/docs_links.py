"""Keep repository-relative Markdown usable on GitHub and in MkDocs."""

import re
from pathlib import Path


def on_page_markdown(markdown, page, config, **kwargs):
    # The site has its own language switcher. Suffix links are for GitHub.
    markdown = re.sub(r"^(?:English \| \[日本語\].*|\[English\].* \| 日本語)$",
                      "", markdown, flags=re.MULTILINE)

    # Files outside docs/ are served by GitHub, not GitHub Pages.
    source = Path(page.file.abs_src_path)
    root = Path(config.docs_dir).parent

    def repo_link(match):
        target = (source.parent / match[1]).resolve()
        if target.is_relative_to(config.docs_dir):
            return match[0]
        if not target.is_file() or not target.is_relative_to(root):
            raise ValueError(f"{source}: missing repository file {match[1]}")
        return f"]({config.repo_url}/blob/main/{target.relative_to(root)}"

    markdown = re.sub(r"\]\((\.\./[^)#\s]+)", repo_link, markdown)
    return re.sub(r"(\]\((?!https?:)[^)\n]+)\.ja\.md\)", r"\1.md)", markdown)
