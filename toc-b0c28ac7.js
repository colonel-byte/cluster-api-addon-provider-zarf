// Populate the sidebar
//
// This is a script, and not included directly in the page, to control the total size of the book.
// The TOC contains an entry for each page, so if each page includes a copy of the TOC,
// the total size of the page becomes O(n**2).
class MDBookSidebarScrollbox extends HTMLElement {
    constructor() {
        super();
    }
    connectedCallback() {
        this.innerHTML = '<ol class="chapter"><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="index.html">readme</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="security.html">security</a></span></li><li class="chapter-item expanded "><li class="spacer"></li></li><li class="chapter-item expanded "><li class="part-title">Guides</li></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="guides/index.html">README</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="guides/bootstrap-order.html">bootstrap-order</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="guides/deployjob-bash.html">deployjob-bash</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="guides/getting-started.html">getting-started</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="guides/rancher-turtles.html">rancher-turtles</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="guides/sig-operator.html">sig-operator</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="guides/staged-packages.html">staged-packages</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="guides/values-and-secrets.html">values-and-secrets</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="guides/zarf-cli-deploys.html">zarf-cli-deploys</a></span></li><li class="chapter-item expanded "><li class="spacer"></li></li><li class="chapter-item expanded "><li class="part-title">Development</li></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="dev/index.html">README</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="dev/adding-ci.html">adding-ci</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="dev/architecture.html">architecture</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="dev/design-package-stages.html">design-package-stages</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="dev/e2e-testing.html">e2e-testing</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="dev/e2e-walkthrough.html">e2e-walkthrough</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="dev/new-repo-checklist.html">new-repo-checklist</a></span></li><li class="chapter-item expanded "><li class="spacer"></li></li><li class="chapter-item expanded "><li class="part-title">Workflows</li></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="workflows/check-go-mod.html">check-go-mod</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="workflows/codeql.html">codeql</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="workflows/commitlint.html">commitlint</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="workflows/deploy-book.html">deploy-book</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="workflows/install-smoke.html">install-smoke</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="workflows/pre-commit.html">pre-commit</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="workflows/publish-oci-artifact.html">publish-oci-artifact</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="workflows/publish-zarf-package.html">publish-zarf-package</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="workflows/release-please.html">release-please</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="workflows/release.html">release</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="workflows/renovate.html">renovate</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="workflows/scan-lint.html">scan-lint</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="workflows/scorecard.html">scorecard</a></span></li><li class="chapter-item expanded "><li class="spacer"></li></li><li class="chapter-item expanded "><li class="part-title">Agent</li></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="agent/index.html">README</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="agent/choice-capi-client.html">choice-capi-client</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="agent/choice-deploy-job.html">choice-deploy-job</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="agent/choice-external-credential-secret.html">choice-external-credential-secret</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="agent/choice-osv-vendor-overrides.html">choice-osv-vendor-overrides</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="agent/choice-registry-credentials.html">choice-registry-credentials</a></span></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="agent/choice-zarf-package.html">choice-zarf-package</a></span></li><li class="chapter-item expanded "><li class="spacer"></li></li><li class="chapter-item expanded "><li class="part-title">Misc</li></li><li class="chapter-item expanded "><span class="chapter-link-wrapper"><a href="misc/CHANGELOG.html">CHANGELOG</a></span></li></ol>';
        // Set the current, active page, and reveal it if it's hidden
        let current_page = document.location.href.toString().split('#')[0].split('?')[0];
        if (current_page.endsWith('/')) {
            current_page += 'index.html';
        }
        const links = Array.prototype.slice.call(this.querySelectorAll('a'));
        const l = links.length;
        for (let i = 0; i < l; ++i) {
            const link = links[i];
            const href = link.getAttribute('href');
            if (href && !href.startsWith('#') && !/^(?:[a-z+]+:)?\/\//.test(href)) {
                link.href = path_to_root + href;
            }
            // The 'index' page is supposed to alias the first chapter in the book.
            // Check both with and without the '.html' suffix to be robust against pretty URLs
            if (link.href.replace(/\.html$/, '') === current_page.replace(/\.html$/, '')
                || i === 0
                && path_to_root === ''
                && current_page.endsWith('/index.html')) {
                link.classList.add('active');
                let parent = link.parentElement;
                while (parent) {
                    if (parent.tagName === 'LI' && parent.classList.contains('chapter-item')) {
                        parent.classList.add('expanded');
                    }
                    parent = parent.parentElement;
                }
            }
        }
        // Track and set sidebar scroll position
        this.addEventListener('click', e => {
            if (e.target.tagName === 'A') {
                const clientRect = e.target.getBoundingClientRect();
                const sidebarRect = this.getBoundingClientRect();
                sessionStorage.setItem('sidebar-scroll-offset', clientRect.top - sidebarRect.top);
            }
        }, { passive: true });
        const sidebarScrollOffset = sessionStorage.getItem('sidebar-scroll-offset');
        sessionStorage.removeItem('sidebar-scroll-offset');
        if (sidebarScrollOffset !== null) {
            // preserve sidebar scroll position when navigating via links within sidebar
            const activeSection = this.querySelector('.active');
            if (activeSection) {
                const clientRect = activeSection.getBoundingClientRect();
                const sidebarRect = this.getBoundingClientRect();
                const currentOffset = clientRect.top - sidebarRect.top;
                this.scrollTop += currentOffset - parseFloat(sidebarScrollOffset);
            }
        } else {
            // scroll sidebar to current active section when navigating via
            // 'next/previous chapter' buttons
            const activeSection = document.querySelector('#mdbook-sidebar .active');
            if (activeSection) {
                activeSection.scrollIntoView({ block: 'center' });
            }
        }
        // Toggle buttons
        const sidebarAnchorToggles = document.querySelectorAll('.chapter-fold-toggle');
        function toggleSection(ev) {
            ev.currentTarget.parentElement.parentElement.classList.toggle('expanded');
        }
        Array.from(sidebarAnchorToggles).forEach(el => {
            el.addEventListener('click', toggleSection);
        });
    }
}
window.customElements.define('mdbook-sidebar-scrollbox', MDBookSidebarScrollbox);

